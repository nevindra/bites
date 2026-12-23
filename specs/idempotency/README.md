# One Idempotency-Key met by concurrent requests

**Idempotency.tla models the requests that carry one `Idempotency-Key`, the entry the in-memory store keeps for it, the token each claim is taken with, the time that ends an entry and the pressure that drops one, so that a write sent again is answered with the first answer and the handler's work is done once ([ADR 0090](../../docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: c68b828 (2026-12-23)

Changed for [issue 201](https://github.com/nevindra/bites/issues/201): go-redis sends a script again when its reply is lost, so the model has `ClaimLost` and `ClaimAgain` behind `ClaimsResend`, the plant `ClaimKnowsToken` and `Resend.cfg`, and `redis/idempotency`'s claim answers `claimed` to the token that holds it.

Read again for the sharded in-memory store: `idempotency/memory.go` shards entries across `memShard` buckets with intrusive lists (`memShard.claim`, `memShard.complete`, `memShard.release`, `memShard.makeRoom`, `memShard.sweepClaims`). Each key maps to one shard and holds its mutex for the whole step, so the single-key protocol is unchanged.
Read again for the change of 2026-12-15 (issue #38): `pg/idempotency` keeps the Content-Type and the headers as bytes (migration version 2), and `Claim` reads the clock again on each of its three tries and rounds a time under a microsecond up to one. The statements and their order are the same, so the model is unchanged.

Read again for the stores shared by instances, `modules/pg/idempotency` and `modules/redis/idempotency` ([ADR 0118](../../docs/adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md)): each `Claim` is one atomic step on the key (an `INSERT ... ON CONFLICT DO UPDATE ... WHERE expires <= now`, then a `SELECT` of the live row when the key is held; one Lua script), `Complete` replaces whatever the key holds, and `Release` removes only a claim holding the caller's token, which are the steps `Claim`, `Finish` and `Expire` as modelled; no store drops an entry to make room, so `Evict` is not theirs. The model is unchanged: the middleware keeps nothing of a key between its steps, so the requests of one key on two instances meeting one shared entry are the model's requests meeting one entry, and the conformance now plays the runs on two instances sharing each store.

Read again for the change that moved the middleware to `bites/idempotency`, gave the store request and result structs with the clock from `bites.Now(ctx)`, and gave each claim a token that `Release` names: the token is modelled (`ReleaseChecksToken`), and the rest of the model was read against the new files and found unchanged.

Read again for [#44](https://github.com/nevindra/bites/issues/44): the scope hashes every `Authorization` line, `middleware.answerOf` counts headers against `MaxAnswer` too, and `memory.Complete` makes room before it replaces the key's entry, so a `Complete` that finds none leaves the claim for the deferred `Release`, which is the `fail` step as before. `redis/idempotency` changed only how it reads an out-of-memory error and what `Check` asks. The model is unchanged.

Read again for [#200](https://github.com/nevindra/bites/issues/200): the in-memory store counts keys and bytes for the whole store and drops the oldest answer wherever it is, and `memory.Claim` is still one critical section of the key's shard when it writes (a caller that found no room lets go of the lock and looks the key up again); `middleware.Serve` releases after a `Claim` that returned an error (`ClaimError`), and `middleware.keep` tries `Complete` again and then leaves the claim (`FinishUnkept`).

Read again for the change that answers a duplicate only to a caller the route still lets in (ADR 0090): after `store.Claim` found the key held or answered, `middleware.again` runs the rest of the chain, the route's Providers and policies included and the handler left out, and then `middleware.duplicate` answers as before, or what refused is the answer. A duplicate changes no entry either way, and the handler runs for no duplicate, so no step of the model changes; who the route lets in is not modelled and is held by the tests of `bites/idempotency`.

Sources: `idempotency/idempotency.go` (middleware.Serve, middleware.keep, middleware.again, middleware.duplicate, middleware.answerOf, middleware.noteEvictions, newToken), `idempotency/memory.go` (memory.Claim, memory.Complete, memory.Release, memory.reserve, memory.evict, memory.sweep, memory.forget, memShard.unlink), `modules/pg/idempotency/idempotency.go` (Store.Claim, Store.Complete, Store.Release), `modules/redis/idempotency/idempotency.go` (Store.Claim, Store.Complete, Store.Release)

## What it models

One key in one scope on one route and host (other keys, routes, hosts or scopes never meet), up to three requests carrying it (the third with another fingerprint: a method, path, query or body that differs), and the one entry the store keeps: a claim while a request runs, with the token of that request, an answer once one has finished, nothing otherwise. Time is two values: an entry within its time and one past it. A token is the request that took the claim (`owner`): `newToken` makes 16 random bytes for each claim, so two claims never share one.

| Action | Code |
|---|---|
| `Claim(r)` | `middleware.Serve` up to `store.Claim`, one step: `memory.Claim` looks the key up and writes the claim, with `r`'s token, under the lock of the key's shard. A free key (no entry, or past its time) is claimed; a held key goes to `middleware.duplicate` |
| duplicate's answer | `middleware.duplicate`, once `middleware.again` found that the route lets the request in, in order: another fingerprint is a 422 (`mismatch`); a running claim is a 409 with `Retry-After` (`running`); an answer too large to keep is a 409 (`large`); else the replay (`replay`) |
| `Look(r)`, `Write(r)` | only with `ClaimAtomic` FALSE: `Claim` as two steps, so a request that found the key free overwrites whatever was written since |
| `Finish(r, o)` | `Serve` settles the claim when the handler returns or panics. `ok` and `large` did the work: `store.Complete` replaces whatever the key holds with the answer (or the `TooLarge` marker) and a new `TTL`. `fail` (a status outside 200 to 399, a stream, an answer the chain did not produce, a panic): the deferred `store.Release(key, token)` removes the key's claim when it holds `r`'s token, and nothing else |
| `ClaimError(r)` | only with `ClaimFails`: `store.Claim` takes the claim of a free key and returns an error; `Serve` calls `store.Release` with its token and answers 500 |
| `ClaimLost(r)`, `ClaimAgain(r)` | only with `ClaimsResend`: `claimScript` takes the claim of a free key and the reply is lost, then the client sends the same script, any steps of the others later; a claim that holds the caller's own token is `claimed` again |
| `FinishUnkept(r, o)` | only with `CompleteFails`: `middleware.keep` finds every `Complete` failing (the second try and the `TooLarge` marker included) and leaves the claim |
| `Expire` | an answer outlives its `TTL`; with `ClaimsLapse` a claim outlives `InFlight` while its request still runs |
| `Evict` | `memory.evict` drops the answer before its time, oldest first, when another key needs room; a claim within its time is kept |

Properties (ADR 0090):

- `HandlerRunsOnce`: in one life of the key (between two ends of an answer by `TTL`) the work is done once: no run starts beside a run or after one that did its work. A failed run is not counted.
- `NoRunBesideARun`: no two requests run the handler at once.
- `NoRunBesideALiveClaim`: while a claim lives, no request but its owner runs the handler, except one whose own claim passed its `InFlight` while it ran (`lapsed`). This is what the token buys: before it, a request whose claim lapsed and then failed released the claim of the request after it, and a third ran beside the second.
- `NoRunAfterKeptWork`: in one life of the key, no request claims it after one did its work, unless the store dropped the answer to make room.
- `NoForeignAnswer`: a duplicate never gets another request's answer; another fingerprint is refused.
- `ReplayIsKeptWork`: a replay is the answer of a request that did its work; the too-large 409 is for an answer that was too large.
- `NoClaimLeftBehind`: no claim outlives its request (failure, panic and a `Claim` that returned an error included), so a retry is not a 409 until `InFlight` passes. The one claim left on purpose is that of a request whose work the store kept nothing of (`unkept`, empty unless `CompleteFails`).
- `AnswerKept`: the answer of a request that did its work is kept until its `TTL`, or, with nothing of it kept (`unkept`), its claim holds the key.

`life` (answers that ran out their `TTL`), `gen[r]` (the life at which `r` claimed), `lapsed` (the requests whose claim passed its time while they ran), `rerun` (a claim taken after work was done in the same life) and `unkept` (the requests whose work the store kept nothing of) are history variables. An answer that passes its `TTL` makes every request still running lapsed: each claimed the key before that answer was kept, and `idempotency.New` refuses an `InFlight` over the `TTL`, so each one's claim had passed its time already. The model's time has no lengths, so this is written into `Expire`.

## What it leaves out

- Several keys, routes, hosts or scopes; the store's key, which `middleware.storeKey` cuts to 128 bits (a collision); two tokens that are equal (a 2^-128 chance).
- A `Release` that errors (a log line; the claim is left to `InFlight`); a store that takes the `TooLarge` marker after refusing the answer twice (a retry is the `large` 409), and one that takes the second `Complete` (the step `ok`), both held by the tests of `bites/idempotency`; `ErrStoreFull` (a 503 that runs nothing).
- Answer bytes and the byte bound (an answer whose headers and body are over `MaxAnswer` is kept as `TooLarge` by `middleware.answerOf`, and one larger than the whole store by `memory.Complete`: both are the step `large`); the order `evict` drops answers in (any may go).
- The replay's headers, `Idempotent-Replayed`, the access-log attribute, the `noteEvictions` log line; `Required` and the key's syntax (refused before the store); unclaimed methods.
- Two instances behind a balancer with the in-memory store: each has its own store, so each is this model. With a shared store they are this model with the instances not told apart, which the conformance plays on two instances.
- Clocks that differ between instances sharing a store: a claim taken on one ends earlier or later on another by the skew, as `InFlight` shorter or longer.
- A shared store that loses an entry on its own: a Redis that evicts under memory pressure (any `maxmemory-policy` but `noeviction`, since every key has a TTL), restarts without persistence or fails over to a replica that had not received a claim. A lost claim is the step `EvictSparesClaims` forbids; `redis/idempotency`'s `Check` warns of an evicting policy, and the Postgres table is logged so a crash or a failover keeps it.
- A shared store that is full (Postgres out of disk, Redis over `maxmemory` with `noeviction`): `ErrStoreFull`, a 503 that runs nothing.
- A client that goes away: the handler runs on and the answer is kept (`Complete` runs on `context.WithoutCancel`), the step `ok`.

A store written outside this repository is held by the interface: it must keep the contract in the doc comment of `idempotency.Store`, checked by `bitetest.TestIdempotencyStore` (ADR 0086), which these steps assume: `Claim` is atomic per key, an entry past its time no longer exists, `Complete` keeps the answer whether or not the claim is still the caller's, `Release` removes the claim that holds the caller's token and nothing else. A store that breaks one (`ClaimAtomic`, `CompleteAlways`, `ReleaseKeepsAnswers`, `ReleaseChecksToken` FALSE) is a plant. The two shared stores of this repository, `pg/idempotency` and `redis/idempotency`, are held to this spec by the conformance below and by a mutation for each of those four plants.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `Idempotency.cfg` | ok | quick | every property; handler inside `InFlight`, store with room; plants `CompareFingerprint`, `ClaimAtomic`, `ReleaseOnEnd`, `CompleteKeeps`; 750 distinct states |
| `Pressure.cfg` | ok | quick | answers dropped for room: a retry may run again, never beside a run or a live claim, answers stay right; plant `EvictSparesClaims`; 2,096 distinct states |
| `Lapse.cfg` | ok | quick | handler outlives `InFlight`: no run beside a live claim but the lapsed one, no run after work was done, no foreign answer, no claim left behind, work done is kept; plants `CompleteAlways`, `ReleaseKeepsAnswers`, `ReleaseChecksToken`; 10,289 distinct states |
| `LapseRunsTwice.cfg` | violation `HandlerRunsOnce` | quick | accepted race (ADR 0090): a handler longer than `InFlight` loses its claim and a duplicate runs it again, beside the first while it still runs, never after it |
| `Evicted.cfg` | violation `HandlerRunsOnce` | quick | accepted race (ADR 0090): answers dropped under pressure, a request sent again runs again |
| `Failing.cfg` | ok | quick | every property with a store that fails (`ClaimFails`, `CompleteFails`), claims within `InFlight`; plants `ReleaseOnClaimError`, `HoldUnkept` |
| `FailingLapse.cfg` | ok | quick | the failing store with claims that lapse: no run beside a live claim but the lapsed one, no foreign answer, no claim left behind but the unkept one |
| `Resend.cfg` | ok | quick | every property with a client that sends a claim again; plant `ClaimKnowsToken`; 871 distinct states |
| `FailingRunsAgain.cfg` | violation `NoRunAfterKeptWork` | quick | accepted race (ADR 0090): a store that kept nothing of a request's work leaves only the claim, and a request sent again after `InFlight` runs it again |

The race the lapse leaves is now exactly one: a handler that runs longer than `InFlight` loses its claim, a duplicate takes the key and runs beside it. `Lapse.cfg` holds `NoRunAfterKeptWork`, so the second run never starts after the first finished, and `NoRunBesideALiveClaim`, so a third never runs beside the second: the lapsed request's `Release` names its own token and leaves the second request's claim. `NoRunBesideARun`, unchanged, does not hold in `Lapse.cfg` (Claim(1), Expire, Claim(2): two run), which is the race itself. `InFlight` is set above the longest the route takes.

## Calibration

`go run ./cmd/mutate idempotency` runs the nineteen mutations of `mutations.json`, ten in the middleware and the in-memory store, four in each shared store and one more in `redis/idempotency`; each makes its test fail.

| Plant FALSE | Breaks | Run | Mutation test |
|---|---|---|---|
| `CompareFingerprint` | `NoForeignAnswer` | request 1 claims; request 3, another body, gets 409 `running` where it is a 422, and with an answer kept request 3 would be given request 1's answer | `TestTheSameKeyWithAnotherBodyPathOrMethodIsA422AndTheHandlerDoesNotRun` |
| `ClaimAtomic` | `HandlerRunsOnce`, `NoRunBesideARun` | requests 1 and 2 both find the key free, write claims, run | `TestRequestsSentTogetherWithTheSameKeyRunTheHandlerOnce` |
| `ReleaseOnEnd` | `NoClaimLeftBehind` | request 1 fails, its claim stays, retries are 409 until `InFlight` passes | `TestAnAnswerThatIsNot2xxOr3xxIsNotKeptSoTheRetryRunsAgain` |
| `CompleteKeeps` (answer not kept, claim released) | `AnswerKept` | request 1 does its work, its answer is gone, request 2 runs it again | `TestAWriteSentAgainWithTheSameKeyIsAnsweredWithTheFirstAnswerAndTheHandlerRunsOnce` |
| `EvictSparesClaims` (making room may drop a live claim) | `NoRunBesideARun` | request 1 runs, its claim is dropped, request 2 claims and runs beside it | `TestTheMemoryStoreNeverDropsAClaimToMakeRoomForAnother` |
| `CompleteAlways` (`Complete` keeps the answer only while the key holds a claim) | `AnswerKept` | request 1's claim lapses, request 2 claims, fails and releases its own claim, request 1 does its work and its answer is dropped | `TestTheMemoryStoreKeepsTheContractOfEveryStore` |
| `ReleaseKeepsAnswers` (`Release` removes whatever the key holds) | `AnswerKept` | request 1's claim lapses, request 2 claims, request 1 does its work, request 2 fails and its `Release` removes request 1's answer | same test |
| `ReleaseChecksToken` (`Release(key)` with no token, the code before it) | `NoRunBesideALiveClaim` | request 1's claim lapses, request 2 claims, request 1 fails and removes request 2's claim, request 3 claims and runs beside request 2 | `TestARequestThatLostItsClaimAndFailsDoesNotReleaseTheClaimOfTheRequestAfterIt` |
| `ReleaseOnClaimError` (no `Release` after a failed `Claim`, the code before it) | `NoClaimLeftBehind` | request 1's `Claim` takes the claim and fails, request 2 is a 409 | `TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug` |
| `HoldUnkept` (the claim released after a failed `Complete`, the code before it) | `AnswerKept`, `NoRunAfterKeptWork` | request 1 does its work, the store keeps nothing, request 2 runs it again | same test |
| `ClaimKnowsToken` (a claim run again finds the key held, the script before it) | `NoClaimLeftBehind` | request 1's claim is taken and the reply lost, the claim runs again and request 1 is answered 409 `running` with its own claim holding the key | `TestTheRedisStoreFollowsEveryRunTheModelGivesForAPlantedBug` |

## Conformance

`conform_test.go` drives the real app through the exports of `bites`, `bites/idempotency` and `bitetest`: each model request is a `POST` via `Client.Do` on its own goroutine; the handler is held on a channel and takes each step when told (answer, answer over `MaxAnswer`, error, panic); `Options.Clock` and `bitetest.Clock` move time (`Expire` is `Advance` past `InFlight` or `TTL`); `MaxKeys: 1` makes a request of another key drop the answer (`Evict`).

Recorded per step: whether a handler was entered and has returned (`pc`), the answer (`res`: status, `Idempotent-Replayed`, the running or too-large text of a 409), how the handler ended (`out`, from the answer), and for a replay the request that made it (`from`, from the body). The entry is not exported (the store is made inside `idempotency.New`; `NewMemoryForTest` is in a `_test.go` file of the package), so `tlz conform` infers it, the token's owner and the history variables: an answer no entry could give is a run the spec forbids. A shadow of the entry and its owner, never recorded, only chooses steps.

- `TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug`: the shortest run of each plant FALSE, checked against the configuration with plants TRUE; where the code refuses a step the planted model takes, it records what the code did. One extra request is sent after, which a key whose entry was lost answers differently.
- `TestTheCodeDoesWhatTheAcceptedRacesSayItDoes`: `LapseRunsTwice.cfg`, `Evicted.cfg` and `FailingRunsAgain.cfg` against `Lapse.cfg`, `Pressure.cfg` and `FailingLapse.cfg`; the code does run the handler again.
- `TestTheCodeFollowsTheModelInSeededRandomOrders`: 40 seeded orders of up to 14 steps per `ok` configuration.

The configurations with `ClaimFails` or `CompleteFails` give the middleware a `Store` that fails when told, over a small map store the test holds to `bitetest.TestIdempotencyStore`, or over each shared store.

With each mutation back in, conformance fails on all but `ClaimAtomic`, which cannot be held from outside: lookup and write sit in one locked section of `memory.Claim`, so the planted `Look` is played as the `Claim` and `Write` is no step. `TestRequestsSentTogetherWithTheSameKeyRunTheHandlerOnce` (eight requests with one key, ten times: one handler entered, the rest 409) and `bitetest.TestIdempotencyStore` (eight callers, sixty rounds) cover it; its mutation opens a five-millisecond gap between lookup and write and both fail. With `ReleaseChecksToken`'s mutation in, the planted run of `Lapse.cfg` fails conformance: request 3 runs where the model says it is a 409.

A claim sent again is played against a `Store` that runs the claim, waits for the step and runs it again with the same claim, over `redis/idempotency` only: `pgx` sends no statement twice, and the in-memory store is called in the process.

The shared stores are played by `shared_test.go` on two instances of the app, each with its own `idempotency.New` over one store, request `n` sent to instance `n % 2` on one `bitetest.Clock`; the configurations with `Evicts` are left out, since a shared store drops nothing to make room. `pg/idempotency` runs on a schema of its own (`pgtest.Open`, skipped without `BITES_PG_URL`), `redis/idempotency` under a prefix of its own (skipped without `BITES_REDIS_URL`).

- `TestThePostgresStoreFollowsEveryRunTheModelGivesForAPlantedBug` and `TestTheRedisStoreFollowsEveryRunTheModelGivesForAPlantedBug`: the planted run of each plant of `Idempotency.cfg`, `Lapse.cfg` and `Failing.cfg`, and on Redis of `Resend.cfg`.
- `TestTheSharedStoresDoWhatTheAcceptedRaceSaysTheyDo`: `LapseRunsTwice.cfg` against `Lapse.cfg`, on each store.
- `TestTheSharedStoresFollowTheModelInSeededRandomOrders`: 20 seeded orders of up to 14 steps of `Idempotency.cfg`, `Lapse.cfg`, `Failing.cfg` and `FailingLapse.cfg`, on each store, and of `Resend.cfg` on Redis.

Each store's mutations: `ClaimAtomic` takes out the guard that a claim replaces only an ended entry (the `WHERE t.expires <= $5` of the `INSERT`, the liveness test of the claim script), so every caller is `Claimed`, which `TestTheStoreKeepsTheContractOfEveryIdempotencyStore` in the module fails (the suite's eight callers, and every subtest that expects `Running`); a claim through HTTP cannot be split, as for the memory store. `CompleteAlways` keeps an answer only over a claim (an `UPDATE ... WHERE token IS NOT NULL`, a script that returns when the key is not a claim), `ReleaseKeepsAnswers` lets `Release` remove an answer, `ReleaseChecksToken` lets it remove any claim; each fails the planted run of `Lapse.cfg` in the store's conformance test, at its last observation.

## How to run it

```sh
curl -fsSL https://raw.githubusercontent.com/nevindra/tlz/main/install.sh | sh  # once: tlz
cd specs && go test -run Configuration .                  # the model, its plants and calibration
cd specs && go test ./idempotency                         # conformance of the code to the model, the shared stores skipped
cd specs && BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres BITES_REDIS_URL=redis://127.0.0.1:56379 go test ./idempotency   # and on each shared store
cd specs && BITES_PG_URL=... BITES_REDIS_URL=... go run ./cmd/mutate idempotency   # each mutation must fail its test (both variables, or a store's mutation is a skip and fails)
```
