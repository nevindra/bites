# Handler timeout and engine deadline watchdog

**HandlerTimeout.tla models bites.Timeout (pooled deadline timers and late-success handling) and the engine's default Limits.HandlerTimeout watchdog (SetDue, EndDue, Expire, and dueWake), so that a stale timer callback never cancels a reused request, late successes are kept, the watchdog ignores external Timeout deadlines, Expire and EndDue agree on cancellation, and no active deadline is stranded ([ADR 0032](../../docs/adr/0032-four-first-party-middleware.md), [ADR 0049](../../docs/adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 1671535 (2026-12-23)

Changed when the conformance test failed in CI: `Ctx.Expire` read `stExternalDue` before `c.due`, so a deadline `SetExternalDue` stored between the two reads was taken for the engine's own. The model had the two reads as one step and could not show it. They are now steps of their own (`T_ExpireRead1`, `T_ExpireRead2`, `T_ExpireCommit`), with the plant `ExpireReadsDueFirst`. The effect was small: `Expire` fires only a due time that has passed, so the watchdog could end a `Timeout` that was over already and not one with time left.

Sources: `run.go` (newTimeout, deadline.expire, App.lateKept), `internal/engine/due.go` (Exchange.SetDue, Exchange.EndDue, Server.dueWake, Server.expireDue), `internal/reqctx/reqctx.go` (Ctx.SetDue, Ctx.SetExternalDue, Ctx.EndDue, Ctx.Expire)

## What it models

Two protocol modes checked together from `Init`:

| Mode | Actions | Code |
|---|---|---|
| `timeout` | `T_ExtStep1`, `T_ExtStep2`, `T_ExpireRead1`, `T_ExpireRead2`, `T_ExpireCommit`, `T_TimerTrigger`, `T_TimerExpire`, `T_Req1Return`, `T_Req2Reuse` | `run.go` (`newTimeout`, `deadline.expire`, `lateKept`) and `internal/reqctx/reqctx.go` (`Ctx.SetExternalDue`, `Ctx.Expire`) |
| `watchdog` | `W_SetDue1`, `W_SetDue2`, `W_Tick`, `W_WakeStart`, `W_WalkInspect`, `W_ExpireRead`, `W_ExpireCommit`, `W_WalkFinish`, `W_EndDue` | `internal/engine/due.go` (`SetDue`, `EndDue`, `dueWake`, `expireDue`) and `internal/reqctx/reqctx.go` (`Ctx.Expire`, `Ctx.EndDue`) |

Each property is an invariant:

- `NoCrossRequestCancel`: a stale `deadline.expire` callback from request 1 never cancels request 2's context after pool reuse.
- `LateSuccessKept`: when `Timeout` fires before a handler returns a 2xx/3xx non-stream answer, that answer is kept instead of replaced by 503.
- `WatchdogIgnoresExternal`: the engine watchdog's `Ctx.Expire` never fires the due time of an external `Timeout`.
- `CancelAgreesWithLate`: once `EndDue` and the watchdog walk finish, `c.Cancel(DeadlineExceeded)` happened if and only if `EndDue` reported `DueFired`.
- `NoStrandedDeadline`: an active `SetDue` deadline is never left with the watchdog idle and unarmed.

## What it leaves out

- **Panic unwinding** in `newTimeout` (deferred `ClearExternalDeadline` + `dl.timer.Stop()`, never returning `dl` to the pool).
- **31-bit wraparound and `DueTick` spacing** of `dueSchedule`.
- **Chunked shard traversal** (`dueChunk = 256`) in `expireDue`.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `HandlerTimeout.cfg` | ok | quick | both timeout and watchdog modes; plants `StopBeforePool`, `KeepLateSuccess`, `ExternalFlagFirst`, `ExpireReadsDueFirst`, `ExpireUsesCAS`, `WatchdogStoreBeforeLoad`; 94 distinct states |

## Calibration

- `StopBeforePool = FALSE` (returning `dl` to `sync.Pool` even when `dl.timer.Stop()` returned false) fails `NoCrossRequestCancel`.
- `KeepLateSuccess = FALSE` (turning a late 2xx answer into 503) fails `LateSuccessKept`.
- `ExternalFlagFirst = FALSE` (storing `c.due` before setting `stExternalDue`) fails `WatchdogIgnoresExternal`.
- `ExpireReadsDueFirst = FALSE` (reading `stExternalDue` before `c.due` in `Ctx.Expire`) fails `WatchdogIgnoresExternal`.
- `ExpireUsesCAS = FALSE` (storing `DueFired` unconditionally in `Ctx.Expire` without CAS) fails `CancelAgreesWithLate`.
- `WatchdogStoreBeforeLoad = FALSE` (checking `wd.armed` before storing `c.due` in `SetDue`) fails `NoStrandedDeadline`.

## Conformance

`conform_test.go` exercises real `bites.App`, `bites.Timeout`, `Limits.HandlerTimeout`, and `reqctx.Ctx` across all five protocols and verifies every trace with `tlz conform`. The mutations in `mutations.json` test each of the six guards across `run.go`, `internal/engine/due.go`, and `internal/reqctx/reqctx.go`.

## How to run it

```sh
cd specs && go test ./handler-timeout/... && go test -run Configuration .
cd specs && go run ./cmd/mutate handler-timeout
```
