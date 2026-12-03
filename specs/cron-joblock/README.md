# One Cron job on several instances sharing a JobLock

**CronJobLock.tla models the instances of an application that each run the same `bites.Cron` job against one shared `JobLock`, each with a clock the host can step, a timer for the next occurrence, at most one run going, and a Service that can stop ([ADR 0092](../../docs/adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-a-job-lock-lets-one-instance-run-each-occurrence.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 2154dd8 (2026-12-03)

Sources: `cron.go` (cronJob.begin, cronJob.armLocked, cronJob.fire, cronJob.run, cronJob.claim, cronJob.end), `joblock.go` (MemoryJobLock.Claim)

## What it models

One job whose occurrences are due every `Period` of the instance's own clock, and `Instances` that run it. An instance's clock reads `base + skew`: `base` is what a `bitetest.Clock` moves (its timers fire on it), `skew` is the host stepping the clock under the app. Time units are minutes in the conformance test: `Period = 1`, `Grace = 1` (`cronGrace`), `Ttl = 60` (`cronClaimTTL`).

| Action | Code |
|---|---|
| `Advance(i)` | `clk.Advance(Period)`: each timer that falls due fires, earliest first, with the clock at its time, and so does one the call arms. Each firing is `cronJob.fire(g)`: a clock that went back makes it re-arm the same occurrence and wait; otherwise it arms the next occurrence (`armLocked`) before any run starts, then decides a run, a skip for a run still going, or a skip for a time more than `cronGrace` past |
| `Jump(i)` | the host steps the instance's clock, forward (a paused process, a suspended laptop) or back, by a `Deltas` value: the timers stay, the reading moves |
| `ClaimStep(i)` | `cronJob.run` asks `cronJob.claim`, which calls `MemoryJobLock.Claim` on the occurrence's key, judged on the caller's clock: true when the key has no claim or its claim has ended, and the new claim ends at the reading plus ttl. A done ctx claims nothing, so a run that asks after Stop is skipped |
| `ClaimError(i)` | `claim` meets a store that fails, panics or hangs: the occurrence is skipped, never run without the lock |
| `Finish(i)` | `fn` returns (an error or a panic is logged, the schedule goes on): `running` is false again |
| `End(i)` | `cronJob.end` after the app cancelled the job's ctx: stops the timer, arms no more, waits for a run in progress without stopping it |
| `StaleFire(i)` | the callback of a timer an earlier arming set arrives late (a clock whose `Stop` does not recall a started callback): `fire(g)` with `g` older than `c.gen` |
| `LateFire(i)` | the callback already started when `Stop` ran arrives after it |

`StaleFire` and `LateFire` are the environment's, taken at most `StaleMax` and once per instance; the rest are the application's and the host's.

Properties, the promises of ADR 0092:

- `OneInstancePerOccurrence`: with a lock, one instance runs an occurrence (its claim is held the whole ttl, so an instance whose clock is behind cannot take it after the first ended).
- `NeverRepeated`: an instance never runs an occurrence twice, a clock set back included (the next occurrence is always after the one waited for).
- `NoOverlap`: runs never overlap on one instance; an occurrence due while the last run goes is skipped, not queued.
- `NoLateRun`: a run starts at its due time or within the grace after it, never in a catch-up burst after a pause.
- `NoEarlyRun`: a clock set back makes the job wait for its time, not run before it.
- `NoRunAfterStop`: after Stop no run starts.
- `StaleIgnored`: a timer replaced by a later arming, or stopped, changes nothing when it fires late: no timer armed, nothing skipped, no false "the clock went back" log, no run.

## What it leaves out

- **One job, the schedule's text and its zone.** A schedule is a gap of `Period`: the parser, daylight saving, and the `ok = false` of a spec with no further time (occurrences stop at `K`, out of reach in the configurations) are `cronspec.go`'s, and the log's `dropped` count (counted in `cronJob.fire`, bounded by `cronCountSkipped`) is not modelled: none is a rule several actors keep.
- **What `fn` does.** A run ends with `Finish`; an error, a panic, the log lines and `ScheduledAt`'s value (which the conformance test reads to say which occurrence ran) are not modelled.
- **An instance that dies mid-run or after its claim.** The occurrence is lost, which the ADR accepts ("at most once, not exactly once"); no step loses it, and a lost occurrence breaks no promise above.
- **A store that records a claim and then fails the call.** `Claim` is one step that takes the key or does not.
- **The ten seconds of `cronClaimTimeout`.** A hang is a `ClaimError`, or the end of the claim by `End`.
- **Real time.** Time is integers, one tick a `Period`; the `now - 1ns` in `fire` is `NextOcc`'s "at or after now".
- **Several jobs, other jobs' lock keys, a lock other than the in-memory one.** `bitetest.TestJobLock` holds an implementation to the lock's promises; this spec is what the job does with them.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `CronJobLock.cfg` | ok | quick | two instances, five occurrences, each clock advanced twice and stepped once, a stop on either, a late callback of a replaced or stopped timer: every promise; plants `ClaimFirst`, `GuardBusy`, `GuardGrace`, `GuardBack`, `GuardGen`, `GuardStop`; 388,964 distinct states |
| `CronJobLockWide.cfg` | ok | full | the same with six occurrences and three advances of each clock; 5,146,432 distinct states (about 15 s) |
| `NoLock.cfg` | violation `OneInstancePerOccurrence` | quick | the zero `CronOptions`: no lock, every instance runs every occurrence (the start-up line says `lock none`) |
| `ClaimEnds.cfg` | violation `OneInstancePerOccurrence` | quick | a claim is held for its ttl and no longer: an instance asking a whole ttl after the first claimed gets the occurrence again (this cfg sets `Ttl = 1`, one `Period`, where the other configurations and the code have the hour `cronClaimTTL`, which stands for more than any lateness or skew an instance that can still run it has; one unit puts the race in view) |
| `OverlapAcrossInstances.cfg` | violation `OneRunAtATime` | quick | the accepted race: a claim is not a lease and the next occurrence is another key, so a job that outlasts its gap overlaps itself across instances (never on one) |

The last three fail on rules the ADR leaves out.

## Calibration

Each plant is a `FALSE` guard in `CronJobLock.cfg` with a mutation of the code in `mutations.json`, held by a core test that fails with the guard out.

| Plant (code guard removed) | Property it breaks, and how | Test that holds it |
|---|---|---|
| `ClaimFirst` (`run` calls `fn` without claiming) | `OneInstancePerOccurrence`: both instances reach the time and both run it | `TestTwoInstancesRacingForTheSameMinuteRunItOnceBetweenThem` |
| `GuardBusy` (`busy` in `fire`) | `NoOverlap`: a second occurrence comes due while the first run is still in its claim, and a second run starts | `TestACronRunThatIsStillGoingWhenTheNextIsDueIsSkippedAndLoggedNeverOverlapped` |
| `GuardGrace` (`late <= cronGrace`) | `NoLateRun`: the host steps the clock forward past the grace and the timer's run starts late | `TestACronTimerThatFiresMinutesAfterItsTimeBecauseTheProcessWasPausedSkipsTheRunAndNeverBursts` |
| `GuardBack` (the `now.Before(c.due)` wait) | `NoEarlyRun`: the host sets the clock back after the first run, the next timer fires before its time, and the occurrence runs before it | `TestACronJobNeverRepeatsATimeWhenTheClockIsSetBack` |
| `GuardGen` (`g != c.gen`) | `StaleIgnored`: the first timer's callback arrives after the second was armed, finds the clock before the new time, arms a third timer and logs that the clock went back | `TestACronTimerOfAnEarlierArmingThatArrivesLateIsIgnoredAndArmsAndLogsNothing` |
| `GuardStop` (`c.stopped` and `c.ctx.Err()`) | `StaleIgnored`: the callback already started when Stop ran arrives after it and arms a timer on a stopped job (and starts a run once the clock reaches the time, which is `NoRunAfterStop`) | `TestACronTimerCallbackThatWasAlreadyStartedWhenTheServiceStoppedStartsNoRunAndArmsNoTimer` |

The conformance test also plays the planted run of the first four (`ClaimFirst`, `GuardBusy`, `GuardGrace`, `GuardBack`); the last two it cannot reach (below).

## Conformance

`conform_test.go` drives the real job on two `bites.App`s sharing one `NewMemoryJobLock`, each with its own `bitetest.Clock` under a skew the test sets, through each planted run above and 24 seeded random orders, and checks the recording with `everystate conform` against `CronJobLock.cfg` with its plants TRUE. It uses only what `bites` and `bitetest` export:

- `Advance(i)` is `Clock.Advance` of the instance's clock, so the timers fire through the code's own `fire`; `Jump(i)` is the skew under that clock, which `bites.Now` and the job read.
- Each App's lock wraps the shared `MemoryJobLock` and holds a `Claim` until the test lets it through, so the step between a started run and its claim is taken one at a time; `ClaimError` makes it return `(true, err)`, which the job must still not run on. `fn` is held on a channel, as in the pgjobs conformance.
- The recording is read from the code: the timer armed (`Pending` and `Next` of the clock), the `Claim` made and the lock's answer (a claim's end is the caller's `bites.Now(ctx)` plus the job's ttl), the calls of `fn` with their `ScheduledAt`, and whether a run is going. A run is a goroutine of `cronJob.run`, and one that has not yet reached the lock or `fn` is in no stack dump, so a run the timer decided is the goroutine count going up (`runtime.NumGoroutine`) and a run that ended is the stack no longer holding `bites.(*cronJob).run`. The clock's base and the skew are the test's inputs; `stopped` is its `Shutdown`.
- Where the model's planted run goes on and the code refuses (a second run skipped as busy, a late run skipped as late, a run that waits for a clock set back), the test records what the code did, then takes the steps that end every run in progress (`settle`), so the recording ends where the broken promise can be read.
- `End` on an instance with a run going leaves the `Shutdown` running (it waits for the run) and takes the run's own `ClaimStep` or `Finish` after it, as the model does.

What it cannot reach: `StaleFire` and `LateFire` are a callback of a replaced or stopped timer, which a clock delivers only when its `Stop` does not recall a started callback, and `internal/clock`'s fake never does. The conformance of `GuardGen` and `GuardStop` plays the planted run up to that step and checks it; `TestACronTimerOfAnEarlierArmingThatArrivesLateIsIgnoredAndArmsAndLogsNothing` and `TestACronTimerCallbackThatWasAlreadyStartedWhenTheServiceStoppedStartsNoRunAndArmsNoTimer` (`cron_test.go`) call the captured callback with a fake clock that keeps each timer's function, and are what the two mutations fail.

The steps inside one locked section of `fire` (arming the next occurrence, the decision and `c.running = true`) are one model step, and no test can stop between them.

## How to run it

```sh
npm ci --prefix specs                          # once: the pinned model checker
cd specs && go test -run Configuration .       # the model, its plants and calibration
cd specs && go test ./cron-joblock             # conformance of the code (no database needed)
cd specs && go run ./cmd/mutate cron-joblock   # each mutation must fail its test
cd specs && go test -specs.all -run Configuration .   # also the full tier
```
