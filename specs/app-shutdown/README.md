# Component start and shutdown

**AppShutdown.tla models Component start and shutdown in bites.App, so that Shutdown never deadlocks with a failing Start, every started component is stopped once, no unstarted component is stopped, and stopServices runs in reverse registration order ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: b743752 (2026-12-17)

Sources: `service.go` (App.beginComponents, App.runStarts, lifecycle.markClosed, App.beforeShutdown, App.stopServices)

## What it models

Two actors, Starter (`beginComponents` / `runStarts`) and Stopper (`beforeShutdown` / `stopServices`), operating over `N = 2` components. Each action maps to `service.go`:

| Action | Code |
|---|---|
| `StartBegin`, `StartEnter`, `StartSucceed`, `StartFail`, `StartAllDone` | `App.beginComponents` and `App.runStarts`: appends each component to `lc.live`, runs `Start`, sets `ls.started` unless `lc.stopTaken` is already true (stopping a late finisher itself) |
| `StarterTakeBeforeOnce`, `StarterStopBegin`, `StarterStopStep`, `StarterStopFinish` | `App.beginComponents`: on `Start` failure, takes `beforeOnce`, runs `stopServices`, closes `startDone` |
| `StopCall`, `StopWaitDone`, `StopWaitEarly` | `lifecycle.markClosed` and `App.beforeShutdown`: marks `lc.closed`, waits for `startDone` outside `beforeOnce.Do` (bounded by shutdown context), then runs `beforeOnce` |
| `StopEnterStopServices`, `StopperStopStep`, `StopperStopFinish` | `App.stopServices`: sets `lc.stopTaken`, snapshots `lc.live`, stops started components in reverse registration order, closes `stopDone` |

Each property is an invariant:

- `NeverStopUnstarted`: a component whose `Start` never returned `nil` is never passed to `Stop`.
- `StoppedAtMostOnce`: no component's `Stop` is called more than once (catching the race where a late-finishing `Start` and `stopServices` both stopped the same component).
- `StartedIsStopped`: once both Starter and Stopper finish, every started component was stopped.
- `StoppedInReverseOrder`: `stopServices` stops components in strict reverse registration order.
- `NoBeforeOnceDeadlock`: Starter never blocks on `beforeOnce` while Stopper holds `beforeOnce` waiting on `startDone`.

## What it leaves out

- **Migrations and Checks** (`migrateAndCheck`) before the first `Start`.
- **Managed `io.Closer` fallback** when `nLive == 0` after a migration or check failure.
- **`ComponentTimeout` abandonment** when a `Start` or `Stop` ignores its context and never returns.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `AppShutdown.cfg` | ok | quick | two components; plants `WaitOutsideBeforeOnce`, `StopLateStart`, `NoDoubleStop`, `ReverseStopOrder`, `OnlyStopStarted`; 105 distinct states |

## Calibration

- `WaitOutsideBeforeOnce = FALSE` (waiting on `startDone` inside `beforeOnce.Do`) fails `NoBeforeOnceDeadlock`.
- `StopLateStart = FALSE` (not stopping a component whose `Start` returns after `stopTaken`) fails `StartedIsStopped`.
- `NoDoubleStop = FALSE` (setting `ls.started = true` even when `stopTaken` is already true) fails `StoppedAtMostOnce`.
- `ReverseStopOrder = FALSE` (stopping in forward order) fails `StoppedInReverseOrder`.
- `OnlyStopStarted = FALSE` (skipping the `ls.started` guard in `stopServices`) fails `NeverStopUnstarted`.

## Conformance

`conform_test.go` drives real `bites.App` instances with `bites.Service` components over loopback listeners across normal shutdown, failing `Start`, Shutdown racing a failing `Start`, and a late-finishing `Start` after `waitStart` times out, checking every recorded trace with `tlz conform`. The mutations in `mutations.json` verify each of the five guards in `service.go`.

## How to run it

```sh
cd specs && go test ./app-shutdown/... && go test -run Configuration .
cd specs && go run ./cmd/mutate app-shutdown
```
