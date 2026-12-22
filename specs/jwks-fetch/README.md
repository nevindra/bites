# One fetch of a JSON Web Key Set at a time

**JwksFetch.tla models the lookups of one `jwt.JWKS` key source: the lock that lets one fetch run, the `MinRefresh` wait after an attempt, a lookup that stops waiting when its context ends, the background refresh of a stale set and what a fetch leaves in the cache, so that no two fetches run at once, none begins inside `MinRefresh`, a cached set is never lost (not to an endpoint that is down, and not to a document with no usable key) and no lookup is told a cached kid is unknown ([ADR 0062](../../docs/adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 5dec44d (2026-12-23)

The spec found one real violation when it was written (2026-12-15), fixed with it: `refreshInBackground` decided on a `canFetch` read before it had `fetching`, so a lookup of a stale set that read before another fetch ended could fetch again at once, inside `MinRefresh` (the plant `RefreshRechecks`). It now reads again once it holds `fetching`.

Sources: `jwt/jwks.go` (jwks.Key, jwks.refreshInBackground, jwks.fetchAndStore, jwks.fetch)

## What it models

One key source, three lookups that each call `Key` once for the kid `k1` or `k2`, an endpoint that publishes `k1` and, once rotated, `k2`, and the source's `fetching` channel. It starts with no set or with `k1` cached. Each action names the code it stands for:

| Action | Code |
|---|---|
| `Ask(l)` | the first read under `mu`: a fresh set with the kid answers; else the lookup goes on with what it read |
| `Stale(l)` | a stale set with the kid: `refreshInBackground` tries `fetching` without blocking, and the lookup answers |
| `Recheck(l)` | the refresh reads again with `fetching`, then fetches or releases |
| `Acquire(l)` | either `select` of `Key` takes `fetching` |
| `GiveUp(l)` | the second `select` returns on `ctx.Done()` |
| `Decide(l)` | the second read under `mu`: answer from the cache, or begin a fetch |
| `Finish(l)`, `FinishRefresh(l)` | `fetchAndStore` and the answer after it |
| `Expire`, `Elapse` | `MaxAge` and `MinRefresh` pass |
| `Rotate`, `Toggle`, `Hollow` | the issuer publishes a new kid, the endpoint goes down or comes back, or answers a document with no usable key |
| `Cancel(l)` | the request's context ends |

The properties:

| Property | It says |
|---|---|
| `OneFetch` | no two fetches run at once |
| `CooldownHeld` | no fetch begins within `MinRefresh` of the end of the last one |
| `SetKept` | a set once cached is never lost to a failed fetch, a fetch that parses to no key being one |
| `NoRefusalOfACachedKid` | no lookup is answered "unknown" for a kid the cache holds then |
| `OutcomeIsTheEndpoints` | a fetch fails only when the endpoint fails, never because a caller left |
| `CancelledLeaves` (temporal) | a waiting lookup whose context ended returns, though the fetch it waits for never does |

## What it leaves out

- **Time as a number.** `fresh` and `cool` move on their own, which takes in more orders than one clock does (a set can age past `MaxAge` while an attempt is still recent).
- **That `MinRefresh` is counted from the end of a fetch and the set's age from its beginning.** `TestMinRefreshIsCountedFromTheEndOfTheLastFetch` holds the first.
- **The 10 second deadline of a fetch** (`refreshTimeout`), the parsing of one key (which keys are usable), a kid-less token, and a fetch that panics. `TestEveryFetchOfTheKeySetHasADeadlineTheRequestsCancellationDoesNotReach` holds the deadline.
- **Which of two waiters takes `fetching` next.** Any may.
- **A select with both cases ready.** Both actions are enabled.

## Configurations

| Configuration | Expects | Tier | What it is |
|---|---|---|---|
| `JwksFetch.cfg` | ok | quick | three lookups, two kids, from no set or a cached one |

## Calibration

Each plant is a guard of the code, TRUE in the configuration. FALSE takes it out, and the model finds the property it keeps. Each has a mutation in `mutations.json` that takes the same guard out of the code, with the test that must then fail.

| Plant | The guard | Breaks | The test its mutation fails |
|---|---|---|---|
| `SingleFlight` | `fetching` holds one value | `OneFetch` | `TestALookupThatWaitedForAFetchTakesWhatItBroughtAndDoesNotFetchAgain` |
| `RereadSet` | the set is read again with `fetching` | `NoRefusalOfACachedKid` | `TestALookupThatWaitedForTheFetchOfItsOwnKidIsNotToldItIsUnknown` |
| `RereadUnderLock` | and the last attempt | `CooldownHeld` | `TestALookupThatWaitedForAFetchTakesWhatItBroughtAndDoesNotFetchAgain` |
| `Cooldown` | no fetch within `MinRefresh` | `CooldownHeld` | `TestAnUnknownKidInsideMinRefreshIsAnsweredWithoutAFetch` |
| `RefreshRechecks` | the background refresh reads again too | `CooldownHeld` | `TestARefreshThatGetsTheLockAfterAnotherFetchEndedDoesNotFetchInsideMinRefresh` (`jwt`) |
| `KeepOnFailure` | a failed fetch leaves the set | `SetKept` | `TestAFetchThatFailsKeepsTheCachedSet` |
| `DetachedFetch` | `context.WithoutCancel` | `OutcomeIsTheEndpoints` | `TestAFetchGoesOnWhenTheLookupThatStartedItLeaves` |
| `WaiterWatchesContext` | the second `select` has a `ctx.Done()` case | `CancelledLeaves` | `TestAWaitingLookupWhoseContextEndsLeavesAndTheLockStaysWithTheFetch` |
| `ReleaseOnlyIfHeld` | the release is deferred only once `fetching` is taken | `OneFetch` | `TestAWaitingLookupWhoseContextEndsLeavesAndTheLockStaysWithTheFetch` |
| `NoKeyIsAFailure` | a document with no usable key is a failed fetch | `SetKept` | `TestAFetchThatParsesToNoKeyKeepsTheCachedSet` |

## Conformance

`conform_test.go` drives a real `jwt.JWKS` with a client whose fetches it holds and answers, and a clock it moves. After each step it records what the source shows: how many fetches began, how many are in flight and what each lookup answered. `spectest.Conform` then checks the run is a behaviour of the spec. The race of `RefreshRechecks` lives between two statements of `Key` with nothing of the caller's between them, so no run from outside forces it; its test is in `jwt`, and calls the refresh as that lookup would.

## Running it

```sh
go test ./jwks-fetch/... .
go run ./cmd/mutate jwks-fetch
```
