# The slots and the backlog of a concurrency limiter

**ConcurrencyLimiter.tla models the requests of one `limit.Concurrency` taking a slot, waiting in its backlog, timing out, leaving, being handed a slot and being sent away by Shutdown, so that no more than `Limit` run, no slot is lost, no waiter is woken for what it did not wait for, and every request that arrived runs or ends ([ADR 0091](../../docs/adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: dbfc352 (2026-12-15)

The limiter moved from the root package to `bites/limit` with the API redesign (ADR 0091), renamed from `ConcurrencyLimiter` to `limit.Concurrency`, and the code was read again for that change against every step of the model: what moved is its reach to the app (the app of a request, its clock, its logger and Shutdown's drain, now through `internal/limithook`), not the slots, the backlog or their guards.

Read again for [#44](https://github.com/nevindra/bites/issues/44): `serve` now answers an error, before touching the limiter, for a `Request` no app is serving, and `wait` unlocks `mu` in a `defer`, giving back a place or a granted slot, when a panic goes through it (the app's clock is the application's code in a test). The locked sections, the word and the guards are the same, so the model is unchanged.

Sources: `limit/concurrency.go` (Concurrency.serve, Concurrency.tryAcquire, Concurrency.wait, Concurrency.finish, Concurrency.release, Concurrency.handOnLocked, Concurrency.drain, Concurrency.push, Concurrency.unlink, Concurrency.getWaiter, waiter.arm, waiter.expire)

## What it models

One limiter, `Requests` requests that each arrive once, and `Waiters` waiter objects (one per request; the pool hands out any of them, or a new one). The running and waiting counts are the two halves of one atomic word, the list changes only under `mu`, and `wait` is one locked section of several steps because the atomic word moves between them. Each action names the function it stands for:

| Action | Code |
|---|---|
| `ArriveFast(r)` | `tryAcquire`: one compare-and-swap takes a slot when nobody waits and fewer than `Limit` run, without the lock |
| `ArriveSlow(r)`, `Lock(r)` | `tryAcquire` fails and `serve` takes `mu` |
| `Read(r)` | top of `wait`'s loop: one read of the word, then take the slot (freed while `serve` took the lock), refuse (`draining` or backlog full), or go on to join |
| `Push(r)` | `getWaiter` and `push`: the waiter joins the list and the waiting half counts it |
| `Recheck(r)` | `wait` reads again after the push: if a slot freed since the first read, it does `unlink`, `Put` and looks again; otherwise `Queued++` and unlock |
| `Arm(r)` | `waiter.arm`, outside the lock |
| `Cancel(r)` | the request's context ends while it waits |
| `Resume(r)` | `wait`'s `select` returns (channel or context) and `wait` takes the lock and reads the waiter's state: hands a granted slot on if the context ended, leaves the list, runs, or answers the 503 counted when it was woken |
| `Finish(r)` | `finish`: `Stop`, then the waiter returns to the pool, channel emptied, only if no callback of its timer can still reach it |
| `Release(r)`, `ReleaseSlow(r)` | `release`: one compare-and-swap when nobody waits, else the lock and `handOnLocked`, which gives the slot to the head of the list or frees it |
| `Fire(w)`, `Expire(w, r)` | the waiter's timer, and `waiter.expire` of the timer request `r` set: it takes the lock and, if the waiter is still waiting, unlinks and wakes it |
| `Drain` | `drain`, as Shutdown starts: wakes every waiter as drained; from then on a request that would have to wait is refused |

`running`, `waiting`, `queued`, `waited`, `shedFull`, `shedWait`, `shedDrain` and `left` are the model's variables, named after the fields of `ConcurrencyStats` (`ShedShutdown` is `shedDrain`); `slot[r]` is the model's own record of who holds a slot.

Each property is an invariant of every configuration unless it says otherwise:

- `NeverOverLimit`: no more than `Limit` requests run.
- `SlotsAccounted`, `NoSlotKeptByTheEnded`: the running count is the number of requests holding a slot, and an ended request holds none (a hand-over that meets a waiter that just expired or left still frees the slot).
- `NoFreeSlotWhileWaiting`: while nobody holds the lock, a waiting request means `Limit` run, so a request arriving just after a release cannot pass the waiters.
- `QueueBounded`, `QueueIsTheWaiting`: no more than `Backlog` wait, the waiting count is the list's length, and the list holds the waiting requests and no other.
- `DrainEmptiesQueue`: once drained, nobody waits.
- `TokenBound`: a waiter's channel holds at most one token, so a send under the lock never blocks.
- `NoStaleTimer`: a waiter is timed out only by the timer of the request it serves, not by one left from its previous request.
- `NoSpuriousWake`: a request leaves the backlog as "left" only when its context ended.
- `NoRunForTheGone`: a slot handed to a request whose context ended is handed on, and the request does not run.
- `Ends` (temporal): a request that arrived and is not running or ended will be, with only the limiter's own steps fair (a handler may never return and a request may never be cancelled, so a waiter ends by its timer if by nothing else).

First come first served holds by construction (`Push` appends, `HandOn` takes the head), so no property says it; `TestRequestsOverTheLimitWaitAndRunInTheOrderTheyArrived` holds it in the code.

## What it leaves out

- **Which waiter's timer fires first.** A model timer fires at any moment in any order, a sound over-approximation: the real ones share `MaxWait` and fire in join order, and the conformance moves the clock in 50 ms steps until a waiter times out, which the 200 ms gap between arrivals makes the head only.
- **Time as a number, `Retry-After`, the 503 bodies, `WaitTotal`, the log line of `shedLocked` and `logShed`, the access record attributes.** None changes who holds a slot.
- **A limiter given to two apps** (`bind`, `others`, `limiterSet`), which the guide says not to do; the model has one app, and `drain` as one step.
- **A request whose context ended before it joined.** It joins and its `select` returns at once: the `Cancel` right after `Push` and `Arm`.
- **A panic inside `wait` itself.** The `defer` leaves the list or hands the slot on, as a request whose context ended does; `TestAClockThatPanicsInTheQueueLeavesTheLimiterUnlockedAndItsSlotsAndPlacesFree` holds it.
- **A handler that panics or returns an error.** `release` runs in a `defer`, so it is the same `Release`; `TestAPanicInAHandlerReleasesItsSlot` holds it.
- **The retry of a failed compare-and-swap.** It is a read again, not a step; each successful `ArriveFast` and fast `Release` is one step.
- **The pool's dropping of an object.** `Push` may take a new waiter instead of a pooled one.
- **Re-arming a timer in place (`Reset`) against a new `AfterFunc`.** One step, `Arm`.

Two guards have no plant, since no order from outside reaches the step they keep out: the waiting test of `tryAcquire` (`s>>32 != 0`), which only matters between `Push` and `Recheck`, and the compare-and-swap of `release` (a plain read and write would let a waiter join between them). Both are single instructions inside a locked section or an atomic word, kept as single steps.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `ConcurrencyLimiter.cfg` | ok | quick | three requests, one slot, one place to wait: every property; plants `LimitGuard`, `BacklogGuard`, `DrainRefuses`, `HandOver`, `RecheckAfterPush`, `LeaveUnlinks`, `HandOnWhenCancelled`, `ExpireChecksState`, `PoolGuard`, `DrainToken`, `DrainWakes`, `ArmsTimer`; 169,785 distinct states |
| `Backlog2.cfg` | ok | quick | two places to wait, so a waiter behind a waiter; 203,247 distinct states |
| `TwoSlots.cfg` | ok | quick | two slots, so a slot frees while another request still runs; 6,938 distinct states |
| `NoBacklog.cfg` | ok | quick | `NoBacklog`: a request is refused at once when `Limit` run; 269 distinct states |

Each is checked in under four seconds. None expects a violation: the ADR accepts no race of this limiter.

## Calibration

Each plant is TRUE in the code; FALSE brings back the bug its guard keeps out. Run is the shortest the checker gives, in states.

| Plant | The guard it takes out | Fails | Run |
|---|---|---|---|
| `LimitGuard` | `tryAcquire` takes a slot only below `Limit` | `NeverOverLimit` | 3 |
| `BacklogGuard` | `wait` refuses a request when `Backlog` wait | `QueueBounded` | 11 |
| `DrainRefuses` | `wait` refuses a request that would wait once drained | `DrainEmptiesQueue` | 7 |
| `HandOver` | `release` with a waiter hands the slot to the head under the lock | `NoFreeSlotWhileWaiting` | 8 |
| `RecheckAfterPush` | `wait` takes the joined waiter back out when a slot freed after its look | `NoFreeSlotWhileWaiting` | 8 |
| `LeaveUnlinks` | a request whose context ended takes its waiter out of the list | `QueueIsTheWaiting` | 10 |
| `HandOnWhenCancelled` | a slot handed over as the context ends is handed on | `NoRunForTheGone` | 12 |
| `ExpireChecksState` | `waiter.expire` does nothing to a waiter that is not waiting | `TokenBound` | 11 |
| `PoolGuard` | `finish` keeps a waiter whose timer may still fire out of the pool | `NoStaleTimer` | 18 |
| `DrainToken` | `finish` empties the channel of a waiter it pools | `TokenBound` | 19 |
| `DrainWakes` | `drain` wakes every waiting request | `DrainEmptiesQueue` | 8 |
| `ArmsTimer` | `wait` arms the waiter's timer for `MaxWait` | `Ends` (liveness) | 10 |

Two are races:

- **`expire` against a hand-off (`ExpireChecksState`).** The timer fires and `waiter.expire` waits for the lock; `release` takes it first and hands the slot to the waiter; `expire` then runs on a waiter no longer waiting. With the plant FALSE it unlinks it, marks it timed out and sends a second token: `TokenBound` fails (the send meets the grant's token and would block under the lock, with the whole limiter), and with `TokenBound` unchecked, `NoSlotKeptByTheEnded` fails after 14 states (answered 503 while its slot stays counted as running). The guard is `if w.state == wWaiting` in `waiter.expire`.
- **A pooled waiter reused under a stale timer (`PoolGuard`).** The slot is granted just as the timer fires; `finish` finds `Stop` false and the state not timed out, so it leaves the waiter to the garbage collector (the pooling decision is the guard, not a generation counter). With the plant FALSE the waiter is pooled, the next request that joins gets it, and the stale callback times that request out before `MaxWait`.

## Conformance

`conform_test.go` drives the real limiter behind a real app on `bitetest` connections, records after each step the fields of `Concurrency.Stats` as the model's variables (`Running`, `Waiting`, `Queued`, `Waited`, `ShedFull`, `ShedWait`, `ShedShutdown` as `shedDrain`, `Left`), and checks the recording with `everystate conform` against the configuration with its plants TRUE. A step no count shows (a request's lock, join or wake) is hidden; up to eight may happen before each observation. It uses only what the core exports: a handler held on a channel per request, `bitetest.Clock` moved by `Options.Clock`, a client that closes its connection to end a context, `App.Shutdown` for the drain, and `Stats`.

- `TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug` plays the model's shortest run for each plant it can (arrivals, releases, cancel, expiry of the head, drain). Where the code refuses a step the planted model takes (the model's second request runs beside the first, the code queues it), it records what the code did. `RecheckAfterPush` needs a step inside one locked section: the app's clock calls a function the first time `wait` reads the time (after the look at the running count, before the join, lock held), and it finishes the running request there.
- `TestTheCodeFollowsTheModelInSeededRandomOrders` takes up to 14 random steps (arrive, arrive racing a release, release, cancel, expire, drain) from 12 seeds for each of the four configurations.
- The recording holds counts, not which request is which, so it cannot show the backlog's order: `TestRequestsOverTheLimitWaitAndRunInTheOrderTheyArrived` does.

Five plants have a step no outside order reaches, so a test of package limit (`limit/concurrency_race_internal_test.go`) plays it: it takes the limiter's lock itself (`HandOnWhenCancelled`, `ExpireChecksState`) or calls `drain` or `finish` on a hand-built state (`DrainRefuses`, `PoolGuard`, `DrainToken`), as `pgmigrate-run` does with a transaction it holds open:

- `HandOnWhenCancelled`: the grant and the end of the context happen before the request takes the lock. The test plays the slot holder, takes `mu`, hands the slot to the waiter, moves the clock past a `Timeout` outside the limiter, and unlocks.
- `ExpireChecksState`: the test calls `waiter.expire` after the hand-over, with the request's wake waiting for the lock beside it.
- `PoolGuard`, `DrainToken`: the test calls `finish`, with no lock held, on a waiter whose stub timer reports that it fired, and on one that holds a token.
- `DrainRefuses`: a request after Shutdown cannot reach an app that stopped accepting, so the test calls `drain` (which locks inside) and then sends the request.

The other seven plants are held by the conformance run and by a bounded test of package limit each (`limit/concurrency_guards_test.go`, `limit/concurrency_test.go`).

## Mutations

`mutations.json` takes each guard out of `limit/concurrency.go`, and the test it names must then fail. Each test is bounded in real time, so a limiter without its guard fails instead of waiting on a clock nobody moves. `BacklogGuard` and `DrainRefuses` each remove one half of the same condition in `wait`, `if l.draining || l.waiting >= l.backlog {`: the first the backlog test, the second `l.draining`.

| Plant | Test that fails |
|---|---|
| `LimitGuard` | `TestARequestThatFindsLimitRunningWaitsInsteadOfRunningBesideThem` |
| `BacklogGuard` | `TestARequestThatFindsTheBacklogFullIsRefusedAtOnceAndNeverJoinsIt` |
| `DrainRefuses` | `TestARequestThatWouldHaveToWaitAfterDrainIsRefusedAtOnce` |
| `HandOver` | `TestARunningRequestThatEndsWithAWaiterHandsItsSlotToTheWaiterAtOnce` |
| `RecheckAfterPush` | `TestARequestThatFindsItsSlotFreedBetweenItsLookAndItsJoinTakesTheSlotInsteadOfWaitingForOne` |
| `LeaveUnlinks` | `TestAClientThatDisconnectsWhileQueuedLeavesTheBacklogAndFreesItsPlace` |
| `HandOnWhenCancelled` | `TestASlotHandedToARequestAsItsContextEndsIsHandedOnAndTheRequestNeverRuns` |
| `ExpireChecksState` | `TestATimerThatFiresAfterAWaiterWasGrantedItsSlotChangesNothing` |
| `PoolGuard` | `TestAWaiterWhoseTimerMayStillFireIsNotGivenBackToThePool` |
| `DrainToken` | `TestAWaiterGivenBackToThePoolHoldsNoTokenInItsChannel` |
| `DrainWakes` | `TestShutdownSendsTheWaitingRequestsAwayAndLetsTheRunningOnesFinish` |
| `ArmsTimer` | `TestARequestThatWaitsMaxWaitIsA503AndLeavesTheBacklog` |

## How to run it

```sh
npm ci --prefix specs                                     # once: the pinned model checker
cd specs && go test -run Configuration .                  # the model, its plants and calibration
cd specs && go test ./concurrency-limiter                 # conformance of the limiter to the model
cd specs && go run ./cmd/mutate concurrency-limiter       # each mutation must fail its test
```
