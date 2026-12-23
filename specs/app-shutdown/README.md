# Component start and shutdown

**AppShutdown.tla models Component start and shutdown in bites.App, so that Shutdown never deadlocks with a failing Start, every started component is stopped once, no unstarted component is stopped, what the start never reached is released once, stopServices runs in reverse registration order, and no Stop runs beside a Drain ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 478fd5c (2026-12-23)

Verified against the working-tree change of [issue 194](https://github.com/nevindra/bites/issues/194) (the commit holding it does not exist yet; move the line above to it). `stopServices` now releases what the start never reached, for every way the start ends, where `beginComponents` did it after a failure alone.

`Service.Drain` was added (2026-12-23, [ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): the Drains run between `beforeShutdown` and `stopServices`, and the model holds that the stop phase waits for them.

Sources: `service.go` (App.beginComponents, App.runStarts, lifecycle.markClosed, App.beforeShutdown, App.startDrains, App.stopServices, App.stopUnreached)

## What it models

Two actors, Starter (`beginComponents` / `runStarts`) and Stopper (`beforeShutdown` / `stopServices`), operating over `N = 2` components, each with or without a `Drain`. Each action maps to `service.go`:

| Action | Code |
|---|---|
| `StartBegin`, `StartEnter`, `StartSucceed`, `StartFail`, `StartAllDone` | `App.beginComponents` and `App.runStarts`: appends each component to `lc.live`, runs `Start`, sets `ls.started` unless `lc.stopTaken` is already true (stopping a late finisher itself) |
| `FailBeforeStarts` | `App.runStarts`: a `Migrate` or a `Check` fails before the first `Start` |
| `StarterTakeBeforeOnce`, `StarterStopBegin`, `StarterStopStep`, `StarterStopFinish` | `App.beginComponents`: on `Start` failure, takes `beforeOnce`, runs `stopServices`, closes `startDone` |
| `StopCall`, `StopWaitDone`, `StopWaitEarly` | `lifecycle.markClosed` and `App.beforeShutdown`: marks `lc.closed`, waits for `startDone` outside `beforeOnce.Do` (bounded by shutdown context), then runs `beforeOnce` |
| `StopperStartDrains`, `DrainReturn` | `App.startDrains`: calls the `Drain` of every started component, each on its own goroutine, unless `lc.stopTaken` is set |
| `StopEnterStopServices`, `StopperStopStep`, `StopperStopFinish` | `App.stopServices`: sets `lc.stopTaken`, snapshots `lc.live`, waits for every Drain, releases what is past it (`App.stopUnreached`), stops started components in reverse registration order, closes `stopDone` |

Each property is an invariant:

- `NeverStopUnstarted`: a component whose `Start` never returned `nil` is never passed to `Stop`.
- `StoppedAtMostOnce`: no component's `Stop` is called more than once (catching the race where a late-finishing `Start` and `stopServices` both stopped the same component).
- `StartedIsStopped`: once both Starter and Stopper finish, every started component was stopped.
- `StoppedInReverseOrder`: `stopServices` stops components in strict reverse registration order.
- `UnreachedIsReleased`, `ReachedIsNotReleasedAsUnreached`: a component past `lc.live` (an `io.Closer`, a `Service` of a `Stop` alone) is released once, and one that was reached is never released that way.
- `NoStopBesideADrain`, `DrainedWereStarted`: no `Stop` of the stop phase runs while a `Drain` does, and only a component whose `Start` returned `nil` is drained.
- `NoBeforeOnceDeadlock`: Starter never blocks on `beforeOnce` while Stopper holds `beforeOnce` waiting on `startDone`.

## What it leaves out

- **Migrations and Checks** (`migrateAndCheck`) before the first `Start`.
- **A `Check` that ignores its context past the grace**: its `Component` is closed while it still runs.
- **`ComponentTimeout` abandonment** when a `Start`, `Drain` or `Stop` ignores its context and never returns.
- **A close during a Drain**: it cancels the Drain's context and then waits in `stopServices` like any other caller. `TestCloseDuringADrainCancelsItsContextAndStopsOnlyOnceItHasReturned` in `service_test.go` holds it.
- **The drain of the requests**, which runs beside the Drains. `TestDrainRunsOnceTheShutdownDelayIsOverBesideTheDrainOfTheRequestsInFlight` holds it.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `AppShutdown.cfg` | ok | quick | two components; plants `WaitOutsideBeforeOnce`, `StopLateStart`, `NoDoubleStop`, `ReverseStopOrder`, `OnlyStopStarted`, `CloseUnreached`, `NoDrainOnceStopping`, `DrainOnlyStarted`, `StopWaitsForDrains`; 660 distinct states |

## Calibration

- `WaitOutsideBeforeOnce = FALSE` (waiting on `startDone` inside `beforeOnce.Do`) fails `NoBeforeOnceDeadlock`.
- `StopLateStart = FALSE` (not stopping a component whose `Start` returns after `stopTaken`) fails `StartedIsStopped`.
- `NoDoubleStop = FALSE` (setting `ls.started = true` even when `stopTaken` is already true) fails `StoppedAtMostOnce`.
- `ReverseStopOrder = FALSE` (stopping in forward order) fails `StoppedInReverseOrder`.
- `OnlyStopStarted = FALSE` (skipping the `ls.started` guard in `stopServices`) fails `NeverStopUnstarted`.
- `CloseUnreached = FALSE` (leaving what `lc.live` does not hold) fails `UnreachedIsReleased`.
- `NoDrainOnceStopping = FALSE` (a Drain called after a failed start has stopped its component) fails `NoStopBesideADrain`.
- `DrainOnlyStarted = FALSE` (draining a component whose `Start` is still running) fails `DrainedWereStarted`.
- `StopWaitsForDrains = FALSE` (a `Stop` beside a `Drain`) fails `NoStopBesideADrain`.

## Conformance

`conform_test.go` drives real `bites.App` instances with `bites.Service` components over loopback listeners across normal shutdown, failing `Start`, Shutdown racing a failing `Start`, a late-finishing `Start` after `waitStart` times out, and a `Drain` held open, checking every recorded trace with `tlz conform`. The mutations in `mutations.json` verify each of the nine guards in `service.go`.

## How to run it

```sh
cd specs && go test ./app-shutdown/... && go test -run Configuration .
cd specs && go run ./cmd/mutate app-shutdown
```
