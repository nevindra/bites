# testing/synctest against the injected clocks (D16, wave 0, agent 0A)

## What was run

- Go go1.27.4 linux/amd64, commit 7f6480f (worktree of master, nothing changed outside this folder).
- Module: this folder is its own module (`go.mod`) with `replace` lines to `../../..`, `modules/cache`, `modules/pgjobs` and `modules/pgmigrate`. It is run with `GOWORK=off`, so the root `go.work` never builds it. Postgres: `BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres`.
- Command: `GOWORK=off go test -count=1 -v .` from this folder. The stability run was `GOWORK=off go test -count=30 -race -timeout 300s -run 'Engine|WebSocket|Cache|Pgjobs|AppBuilt' .`, which passed (3.6 s for 30 runs of eight tests with `-race`).
- No test sets `bites.WithClock`, `pgjobs.Options.Clock` or `bitetest.NewClock`: the code reads the machine's clock (`time.Now`, `time.AfterFunc`, `time.NewTimer`), which inside `synctest.Test` is the bubble's.
- Files: `engine_test.go`, `ws_test.go`, `cache_test.go`, `pgjobs_test.go` (what holds), `probes_test.go` (what does not, each run alone with `PROBE=<name>` because some are meant to crash or hang).

## What holds (all four D16 pieces)

| Piece | Test | Result |
|---|---|---|
| In-memory engine (`bitetest.Start`, `Do`) | `TestEngineInABubble`: GET plus a handler that waits 10 s behind `bites.Timeout(2s)` | PASS. 503 after exactly 2 s of fake time, 0.00 s real. `bitetest.Start`'s `tb.Cleanup` runs inside the bubble and the server's goroutines all end, so `synctest.Test` returns with no leak. |
| Same, App built outside the bubble | `TestAppBuiltOutsideStartedInsideABubble` | PASS. Routes and Registration may be built outside; `Start` and every request must be inside. |
| WebSocket heartbeat on the timer wheel | `TestWebSocketHeartbeatInABubble`: `time.Sleep(30*time.Second)` where the test had `clk.Advance(30*time.Second)`; 5 answered pings, then a client with `NoAutoPong` closed with 1008 at the third interval | PASS, same assertions as `bitetest/websocket_test.go:87`. The wheel's one timer is a `time.AfterFunc` made on a bubble goroutine, so it is the bubble's. |
| `pgjobs` lease, heartbeat | `TestPgjobsHeartbeatKeepsALeaseInABubble`: two Queues on one table, Lease 1 s, a job 3.5 leases long | PASS. `LeaseUntil` 07:00:01 then 07:00:02 (the bubble's 2000-01-01 07:00 local), one run, attempt 1. Real Postgres over TCP works inside the bubble. |
| `pgjobs` lease, run out | `TestPgjobsLeaseRunsOutInABubble`: the dead worker is forged in SQL (state running, lease one fake second); `Work` finds nothing, `time.Sleep(1500ms)`, `Work` reruns it as attempt 2 with the "lease ran out during attempt 1" error | PASS. The existing real test kills a child process, which cannot be in a bubble, so the forge stands in for the crash; the rescue query takes the Queue's `now()` as a parameter, never Postgres's `now()`, which is why this works. |
| Cache TTL, plain ctx | `TestCacheTTLOnAPlainContextInABubble`: Set 1 min, hit at 59 s, miss at 61 s | PASS |
| Cache TTL in a handler | `TestCacheTTLInAHandlerOfTheEngineInABubble` (`Remember` behind a route, 30 s hit, 61 s recompute) | PASS |
| Cache `StaleFor` and background refresh | `TestCacheRememberStaleForInABubble`: stale read at 75 s, `synctest.Wait()` to let the refresh finish | PASS, and `synctest.Wait` is what replaces `bitetest.Clock.Pending`. |
| Cache `Lock` wait and ttl | `TestCacheLockWaitAndTTLInABubble`: a wait of 3 s fails after exactly 3 s; a wait of 20 s gets a lock whose ttl is 10 s after about 10 s; the first holder's `Extend` is `ErrLockLost` | PASS |

A finding in the cache that the injected clock hides: `cache.Lock` (`modules/cache/lock.go:63`) and `Exclusive` (`cache.go:477`) wait with `time.Now` and `time.NewTimer`, not with the app clock, so a `bitetest.Clock` does not move a lock wait today; only the entry's ttl follows it. In a bubble both move together. This is a case where `Clock` fields give a half-working test and synctest a complete one.

## What escapes the bubble, deadlocks or crashes

Each probe is in `probes_test.go`, run as `PROBE=<name> GOWORK=off go test -run TestProbe...`.

1. **Server started outside the bubble, requests inside** (`PROBE=outside`): `fatal error: select on synctest channel from outside bubble`, from `memconn.(*Conn).Read`. It is a `fatal error`, not a panic: the whole test binary dies and no test is reported. This is the shape of a `TestMain` or package-level fixture.
2. **Real TCP listener and client in the bubble** (`PROBE=tcp`, `bites` serving `net.Listen("tcp", "127.0.0.1:0")`, a `Timeout(2s)` route): hangs until `go test -timeout` (15 s real) with no timeout fired. A goroutine blocked in the netpoller is not durably blocked, so the bubble's clock never moves. This rules out synctest for the engine's own loopback tests, TLS over TCP and anything that needs the kernel (ADR 0027 already says bitetest cannot simulate the kernel).
3. **pgx pool made outside the bubble, used inside** (`PROBE=pool`): queries work, even across `time.Sleep(time.Hour)`, but connections made by the call belong to the bubble, and `pool.Close()` from outside then dies with `fatal error: close of synctest channel from outside bubble`. A pool shared by several tests (TestMain, `sync.Once`) cannot be used from bubbles. Inside the bubble, create it and close it in `t.Cleanup` (what `pgjobs_test.go` here does).
4. **A goroutine that never ends** (`PROBE=leak`, a `time.Tick` loop and a `select{}`): `panic: deadlock: main bubble goroutine has exited but blocked goroutines remain`. This is a feature for a test (a leak is found), but a user whose app starts a background goroutine that nothing stops sees a panic where `bitetest` today ignores it. `bitetest.Start` and `app.Close` stop all of bites's own goroutines: none leaked in any passing test above.
5. **`t.Parallel` inside the bubble** (`PROBE=parallel`): `panic: testing: t.Parallel called inside synctest bubble`. Put `t.Parallel()` before `synctest.Test` (not probed: that a parallel parent with a bubble inside works).
6. **The bubble's start time** is 2000-01-01 00:00:00 UTC, not `bitetest.NewClock`'s 2026-01-01. `time.Sleep(time.Until(want))` jumps to any date at no cost (`PROBE=jump` printed 2026-01-01 00:00:00 UTC), so a test of a date-bound rule (a cookie, a JWT, a cron zone) starts with one line.

## Differences of use that D16 should write down

- `Advance(d)` runs the due functions on the caller's goroutine before it returns. `time.Sleep(d)` in the bubble lets every goroutine the timers woke run until they block again, which is the same guarantee in effect (the heartbeat test needed no extra `synctest.Wait`), but a test that wants "the server has set the timer it is about to expire" uses `synctest.Wait()` where it used `Clock.Pending()`. There is no `Next()`.
- The test goroutine must block durably (channel, `time.Sleep`, `sync.WaitGroup`, `select`) for time to move. `bitetest`'s own waits (`Do`, `ReadPing`, `ReadText`) are channel-based and work. A wait on a `sync.Mutex`, real I/O or `Cond` outside the bubble does not.
- Everything the test touches must be created inside: pools, listeners, Apps started, tickers. Registration may be done outside.
- `bitetest`'s own real-time waits (5 s `BITETEST_WAIT`, `time.After` in `TryRead`) become fake seconds in a bubble: harmless, and a hung test now fails instantly instead of after 5 real seconds.
- Needs Go 1.25 or newer (bites is on 1.27).
- Cannot be adopted by a user test that needs a real socket, a shared Postgres pool, `t.Parallel` inside, or a goroutine it does not stop.

## Verdict for D16

All four pieces hold in a bubble with no `Clock` set anywhere, repeatable (30 runs with `-race`). So synctest can replace the injected clocks **in the tests of an application**, and in bites's own `bitetest`-based tests, as the default way to test time. It cannot replace them everywhere:

- **Fully replaces:** `bitetest.Clock` (`Advance`, `Pending`, `Next`) in in-memory tests, with `Pending` as `synctest.Wait`; the module `Clock` fields (`pgjobs.Options.Clock`) for tests; and it fixes the cache lock wait that `Clock` never reached.
- **Does not replace:** any test over a real socket (loopback engine tests, TLS), any fixture shared across tests, and a test that wants to call `Advance` from outside the code's goroutines without blocking. For those a clock must still be injectable. Also, a clock in production code is needed where the application wants one (the `Clock` of `bites.Options` is public API an application may set for its own reasons, and `Provider`/middleware reading `bites.Now(ctx)` relies on it).
- **Recommendation:** do not remove `Options.Clock`, the module `Clock` fields and `bitetest.Clock` in wave 7 as D16 words it ("if all four hold ... removed"). The four hold, but item 2 above (real TCP never advances) and item 3 (shared pool is a fatal error) mean the removal would delete the only way to test time in the engine's loopback tests and in any user test with a shared fixture. Decide in two steps instead: (a) keep `Clock` as written in `API.md`, and add a guide section "Testing time with `testing/synctest`" with the bubble rules above and `bitetest` examples that use no clock (the engine, WebSocket, cache and pgjobs tests here are the examples); (b) remove `Options.Clock` and the module `Clock` fields only if the owner accepts that no test over a real socket, and no application that sets its own clock, uses them, after the loopback tests have been counted (`grep -rn WithClock` over `*_test.go` outside `bitetest` is the count to take). That is a decision for the owner; this probe finds the technical case for removal sound for in-memory tests only.
- Guard to add if `Clock` stays and synctest is documented: `bites.New()` and `bitetest.Start` need no change; a one-line note in the `bitetest.Start` doc that it must be called inside the bubble when the test uses one.
