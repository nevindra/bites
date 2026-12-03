# One Idempotency-Key met by concurrent requests

**Idempotency.tla models the requests that carry one `Idempotency-Key`, the entry the in-memory store keeps for it, the time that ends an entry and the pressure that drops one, so that a write sent again is answered with the first answer and the handler's work is done once ([ADR 0090](../../docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 2154dd8 (2026-12-03)

Sources: `idempotency.go` (Idempotency.serve, Idempotency.duplicate, Idempotency.answerOf, Idempotency.noteEvictions), `idempotency_mem.go` (memoryIdempotency.Claim, memoryIdempotency.Complete, memoryIdempotency.Release, memoryIdempotency.makeRoom, memoryIdempotency.sweepClaims)

## What it models

One key in one scope on one route (other keys, routes or scopes never meet), up to three requests carrying it (the third with another fingerprint: a method, path, query or body that differs), and the one entry the store keeps: a claim while a request runs, an answer once one has finished, nothing otherwise. Time is two values: an entry within its time and one past it.

| Action | Code |
|---|---|
| `Claim(r)` | `Idempotency.serve` up to `store.Claim`, one step: `memoryIdempotency.Claim` looks the key up and writes the claim under one lock. A free key (no entry, or past its time) is claimed; a held key goes to `Idempotency.duplicate` |
| duplicate's answer | `Idempotency.duplicate`, in order: another fingerprint is a 422 (`mismatch`); a running claim is a 409 with `Retry-After` (`running`); an answer too large to keep is a 409 (`large`); else the replay (`replay`) |
| `Look(r)`, `Write(r)` | only with `ClaimAtomic` FALSE: `Claim` as two steps, so a request that found the key free overwrites whatever was written since |
| `Finish(r, o)` | `serve` settles the claim when the handler returns or panics. `ok` and `large` did the work: `store.Complete` replaces whatever the key holds with the answer (or the `TooLarge` marker) and a new `TTL`. `fail` (a status outside 200 to 399, a stream, an answer the chain did not produce, a panic, or a `Complete` that returned an error): the deferred `store.Release` removes the key's claim, whoever's, and nothing else |
| `Expire` | an answer outlives its `TTL`; with `ClaimsLapse` a claim outlives `InFlight` while its request still runs |
| `Evict` | `memoryIdempotency.makeRoom` drops the answer before its time, oldest first, when another key needs room; a claim within its time is kept |

Properties (ADR 0090):

- `HandlerRunsOnce`: in one life of the key (between two ends of an answer by `TTL`) the work is done once: no run starts beside a run or after one that did its work. A failed run is not counted.
- `NoRunBesideARun`: while a claim lives no second request runs the handler.
- `NoForeignAnswer`: a duplicate never gets another request's answer; another fingerprint is refused.
- `ReplayIsKeptWork`: a replay is the answer of a request that did its work; the too-large 409 is for an answer that was too large.
- `NoClaimLeftBehind`: no claim outlives its request (failure and panic included), so a retry is not a 409 until `InFlight` passes.
- `AnswerKept`: the answer of a request that did its work is kept until its `TTL`.

`life` (answers that ran out their `TTL`) and `gen[r]` (the life at which `r` claimed) are history variables.

## What it leaves out

- Several keys, routes or scopes; the store's key, which `Idempotency.storeKey` cuts to 128 bits (a collision).
- A store whose `Claim` or `Complete` errors (a 500 that runs nothing, or a log line that a retry may run again); `ErrIdempotencyStoreFull` (a 503 that runs nothing).
- Answer bytes and the byte bound (an answer over `MaxAnswer` is kept as `TooLarge` by `Idempotency.answerOf`, and one larger than the whole store by `memoryIdempotency.Complete`: both are the step `large`); the order `makeRoom` drops answers in (any may go).
- The replay's headers, `Idempotent-Replayed`, the access-log attribute, the `noteEvictions` log line; `Required` and the key's syntax (refused before the store); unclaimed methods.
- Two instances behind a balancer: each has its own store, so each is this model.
- A client that goes away: the handler runs on and the answer is kept (`Complete` runs on `context.WithoutCancel`), the step `ok`.

A store in another module is held by the interface, not this spec. None exists yet (item 1 of [`roadmap.md`](../../docs/roadmap.md)); a Redis or Postgres `IdempotencyStore` must keep the contract in the doc comment of `bites.IdempotencyStore`, checked by `bitetest.TestIdempotencyStore` (ADR 0086), which these steps assume: `Claim` is atomic per key, an entry past its time no longer exists, `Complete` keeps the answer whether or not the claim is still the caller's, `Release` removes a claim and nothing else. A store that breaks one (`ClaimAtomic`, `CompleteAlways`, `ReleaseKeepsAnswers` FALSE) is a plant. A shared store gets a spec of its own when written (ADR 0096).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `Idempotency.cfg` | ok | quick | every property; handler inside `InFlight`, store with room; plants `CompareFingerprint`, `ClaimAtomic`, `ReleaseOnEnd`, `CompleteKeeps`; 750 distinct states |
| `Pressure.cfg` | ok | quick | answers dropped for room: a retry may run again, never beside a run, answers stay right; plant `EvictSparesClaims`; 2,026 distinct states |
| `Lapse.cfg` | ok | quick | handler outlives `InFlight`: no foreign answer, work done is kept; plants `CompleteAlways`, `ReleaseKeepsAnswers`; 2,629 distinct states |
| `LapseRunsTwice.cfg` | violation `HandlerRunsOnce` | quick | accepted race (ADR 0090): a handler longer than `InFlight` loses its claim and a duplicate runs it again |
| `Evicted.cfg` | violation `HandlerRunsOnce` | quick | accepted race (ADR 0090): answers dropped under pressure, a request sent again runs again |

The lapse goes one step past ADR 0090: `Release(key)` has no claim token, so a request that lost its claim and then fails releases the claim of the one that took the key after it, and a third may run beside the second (the `CompleteAlways` run below). `InFlight` is set above the longest the route takes, and `Lapse.cfg` holds that answers stay right through it.

## Calibration

`go run ./cmd/mutate idempotency` runs the seven mutations of `mutations.json`; each makes its test of the core fail.

| Plant FALSE | Breaks | Run | Mutation test |
|---|---|---|---|
| `CompareFingerprint` | `NoForeignAnswer` | request 1 claims; request 3, another body, gets 409 `running` where it is a 422, and with an answer kept request 3 would be given request 1's answer | `TestTheSameKeyWithAnotherBodyPathOrMethodIsA422AndTheHandlerDoesNotRun` |
| `ClaimAtomic` | `HandlerRunsOnce`, `NoRunBesideARun` | requests 1 and 2 both find the key free, write claims, run | `TestRequestsSentTogetherWithTheSameKeyRunTheHandlerOnce` |
| `ReleaseOnEnd` | `NoClaimLeftBehind` | request 1 fails, its claim stays, retries are 409 until `InFlight` passes | `TestAnAnswerThatIsNot2xxOr3xxIsNotKeptSoTheRetryRunsAgain` |
| `CompleteKeeps` (answer not kept, claim released) | `AnswerKept` | request 1 does its work, its answer is gone, request 2 runs it again | `TestAWriteSentAgainWithTheSameKeyIsAnsweredWithTheFirstAnswerAndTheHandlerRunsOnce` |
| `EvictSparesClaims` (making room may drop a live claim) | `NoRunBesideARun` | request 1 runs, its claim is dropped, request 2 claims and runs beside it | `TestTheMemoryIdempotencyStoreNeverDropsAClaimToMakeRoomForAnother` |
| `CompleteAlways` (`Complete` keeps the answer only while the key holds a claim) | `AnswerKept` | request 1's claim lapses, request 2 claims, request 1 fails and its `Release` removes request 2's claim, request 2's answer is dropped | `TestTheMemoryIdempotencyStoreKeepsTheContractOfEveryIdempotencyStore` |
| `ReleaseKeepsAnswers` (`Release` removes whatever the key holds) | `AnswerKept` | request 1's claim lapses, request 2 claims and does its work, request 1 fails and removes request 2's answer | same test |

## Conformance

`conform_test.go` drives the real app through the exports of `bites` and `bitetest`: each model request is a `POST` via `Server.Do` on its own goroutine; the handler is held on a channel and takes each step when told (answer, answer over `MaxAnswer`, error, panic); `bites.WithClock` and `bitetest.Clock` move time (`Expire` is `Advance` past `InFlight` or `TTL`); `MaxKeys: 1` makes a request of another key drop the answer (`Evict`).

Recorded per step: whether a handler was entered and has returned (`pc`), the answer (`res`: status, `Idempotent-Replayed`, the running or too-large text of a 409), how the handler ended (`out`, from the answer), and for a replay the request that made it (`from`, from the body). The entry is not exported (the store is made inside `NewIdempotency`; `MemoryIdempotencyStore` is in a `_test.go` file of the core), so `everystate conform` infers it: an answer no entry could give is a run the spec forbids. A shadow of the entry, never recorded, only chooses steps.

- `TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug`: the shortest run of each plant FALSE, checked against the configuration with plants TRUE; where the code refuses a step the planted model takes, it records what the code did. One extra request is sent after, which a key whose entry was lost answers differently.
- `TestTheCodeDoesWhatTheAcceptedRacesSayItDoes`: `LapseRunsTwice.cfg` and `Evicted.cfg` against `Lapse.cfg` and `Pressure.cfg`; the code does run the handler again.
- `TestTheCodeFollowsTheModelInSeededRandomOrders`: 40 seeded orders of up to 14 steps per `ok` configuration.

With each mutation back in, conformance fails on all but `ClaimAtomic`, which cannot be held from outside: lookup and write sit in one locked section of `memoryIdempotency.Claim`, so the planted `Look` is played as the `Claim` and `Write` is no step. `TestRequestsSentTogetherWithTheSameKeyRunTheHandlerOnce` (eight requests with one key, ten times: one handler entered, the rest 409) and `bitetest.TestIdempotencyStore` (eight callers, sixty rounds) cover it; its mutation opens a five-millisecond gap between lookup and write and both fail.

## How to run it

```sh
npm ci --prefix specs                                     # once: the pinned model checker
cd specs && go test -run Configuration .                  # the model, its plants and calibration
cd specs && go test ./idempotency                         # conformance of the code to the model
cd specs && go run ./cmd/mutate idempotency               # each mutation must fail its test of the core
```
