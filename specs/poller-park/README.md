# Idle-connection parking and Linux epoll poller

**PollerPark.tla models idle-connection parking, waking, generation filtering, and poller shutdown in the Linux engine, so that at most one goroutine ever owns a connection, no wake during registration is lost, stale events from an earlier park are dropped, and EpollCtl never runs on a closed epfd ([ADR 0005](../../docs/adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: b743752 (2026-12-17)

Read again for the change of issue #196 (2026-12-23): `conn.park` gives back the watch a WebSocket's `OnMessage` left (`conn.dropWatch`) before it sets `pkParking`, while its goroutine still owns the connection. No step the model has moved.

Sources: `internal/engine/park.go` (conn.park, conn.wake, conn.resume), `internal/engine/park_linux.go` (parkState.control, poller.loop, poller.close)

## What it models

One connection across up to two park cycles, the Linux epoll poller loop, an external waker (idle wheel timer or Shutdown), and poller close:

| Action | Code |
|---|---|
| `ParkEnterCtl`, `ParkEpollCtl`, `ParkCommit` | `conn.park` and `parkState.control`: sets `pkParking`, increments `ps.gen` and runs `EpollCtl` under `closeMu.RLock`, then CASes `pkParking -> pkParked` |
| `KernelReady`, `PollerDeliver`, `Waker1Commit` | `poller.loop` and `conn.wake`: receives one-shot epoll events carrying `Pad = gen`, checks `c.ps.gen == Pad`, then wakes via CAS |
| `TimerWakeRead`, `Waker2Commit` | `conn.wake` from the idle timer wheel or `closeFromOutside` |
| `PollerMarkClosed`, `PollerCloseFD` | `poller.close`: sets `p.closed`, drains `p.loop`, acquires `p.closeMu.Lock`, then closes `epfd` |

Each property is an invariant:

- `SingleOwner`: at most one goroutine owns a connection at any time (`owners <= 1`).
- `NoLostWake`: a wake arriving while the connection is registering (`pkParking`) never leaves the connection parked with zero owners.
- `NoStaleGenWake`: an epoll event from an earlier park generation never wakes a later park.
- `NoEpollOnClosedFD`: `syscall.EpollCtl` is never called after `poller.close` closed `epfd`.

## What it leaves out

- **Fallback to `conn.move()`** when parking is disabled or `socketOf` finds no raw kernel socket.
- **Timer wheel registration** (`s.timers().Add` / `Remove`) and shard active-list moves (`setParked`).
- **Multiple connections** sharing one `poller.conns` table.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `PollerPark.cfg` | ok | quick | two park cycles, poller + external waker + close; plants `WakeCAS`, `MarkWokenWhileParking`, `ParkUsesCAS`, `CheckGen`, `CloseMuGuard`; 225 distinct states |

## Calibration

- `WakeCAS = FALSE` (blind store `pkOwned` instead of CAS in `conn.wake`) fails `SingleOwner`.
- `MarkWokenWhileParking = FALSE` (ignoring `pkParking` in `conn.wake`) fails `NoLostWake`.
- `ParkUsesCAS = FALSE` (blind store `pkParked` instead of CAS in `conn.park`) fails `NoLostWake`.
- `CheckGen = FALSE` (skipping `c.ps.gen == uint32(evs[i].Pad)` in `poller.loop`) fails `NoStaleGenWake`.
- `CloseMuGuard = FALSE` (closing `epfd` before acquiring `p.closeMu.Lock()`) fails `NoEpollOnClosedFD`.

## Conformance

`conform_test.go` serves a real `bites.App` over loopback TCP, exercises two full park/wake cycles and clean shutdown, and checks the recorded trace with `tlz conform`. `internal/engine/park_test.go` and `internal/engine/park_linux_test.go` hold the unit tests named in `mutations.json` for all five guards.

## How to run it

```sh
cd specs && go test ./poller-park/... && go test -run Configuration .
cd specs && go run ./cmd/mutate poller-park
```
