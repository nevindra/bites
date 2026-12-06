# The readable-API study, rerun: Sonnet and Opus against the fixed tree

Measured on 2026-12-05 at `153d26b`, Go 1.27.4 on linux/amd64, with the Postgres 18 (`bites-pg`) and Redis 7 (`bites-redis`) containers of the dev machine. This is step 3 of "What to do next" in [`../readable-study/report.md`](../readable-study/report.md): the same six tasks ([`TASKS.md`](TASKS.md), only its "Where" rule changed), run by a fresh Sonnet and a fresh Opus agent against the tree with D1 to D10 closed, counted by that report's method, and judged against the v0.1.0 target set in wave 6C of [`../api-redesign/readable/waves.md`](../api-redesign/readable/waves.md): **no compile error from a guessed name, and every refusal fixed in one round from its message alone**.

## How it was run

- **Two agents, one per model, in parallel**: `sonnet/` wrote hello, crud, auth, upload, realtime, jobs in that order; `opus/` wrote them in the reverse order, starting at `jobs`, so that a guess in `jobs` is not hidden by what `hello` and `crud` taught. Neither saw the first study, the other agent's folder, or this report's predecessor.
- **A module per model, tidied before the run**: each `go.mod` has a `replace` for the core and all 27 modules, and was `go mod tidy`-ed over a throwaway file importing every exported package (39), then the file removed, so `go.sum` was complete. The first study lost a round to a missing `go.sum` line; this one lost none.
- **A database per model** (`study_sonnet`, `study_opus` on `bites-pg`) and a Redis database number per model, so neither agent's tests could meet the other's tables.
- **Binaries out of the repository**: every build was `go build -o /dev/null .`; `git status` after the run shows only the study's sources.
- **What I ran myself**: in all twelve folders, with `GOWORK=off` and both URLs set, `go vet .` printed nothing and `go test -count=1 .` and `go test -race -count=1 .` passed, with no test skipped. I read every `FRICTION.md` in full and reproduced the one framework behaviour a log left unresolved (below).

## What the agents knew before `go doc`: a condition of this run

**Both agents had the repository's `CLAUDE.md` in their context**, loaded with the session, and each says so at the top of every log. It names `app.Public()`, `app.Require(policy, ...)`, `app.Check()`, `bitetest.New(t, app)` with `c.Get(target).Expect(200)`, `Session[T]` with `Set` and `Clear`, the module list, and (through the commit messages in the session's git status) `pg.NewKeyed`, `pg.Describe`, `pgtest.Open`, `App.Guard` and `Options.Hosts`. Neither had a signature from it. The first study does not say whether its agent had the same; it ran in the same repository the same way, so it is likely, but unrecorded. Read this run as "an agent that has read the project's rules page", not "an agent that knows nothing": the routing and testing shapes were not discovered from `go doc` alone. A run that removes it needs an agent started outside the repository with the module fetched by path.

## The main table

A **round** is one run that ended in an error or a failure, counted until a run passes, as `TASKS.md` defines it.

| program | model | compile errors (from a guessed name) | Registration refusals (fixed from the message alone?) | failing rounds | code lines | framework names | tests |
|---|---|---|---|---|---|---|---|
| hello | sonnet | 0 (0) | 0 | 0 | 51 | 4 | 5 |
| hello | opus | 0 (0) | 0 | 0 | 55 | 4 | 5 |
| crud | sonnet | 0 (0) | 0 | 1 | 100 | 20 | 3 |
| crud | opus | 0 (0) | 0 | 0 | 110 | 22 | 2 |
| auth | sonnet | 0 (0) | 0 | 3 | 182 | 42 | 5 |
| auth | opus | 0 (0) | 0 | 0 | 210 | 41 | 2 |
| upload | sonnet | 0 (0) | 0 | 0 | 128 | 22 | 4 |
| upload | opus | 0 (0) | 0 | 0 | 108 | 24 | 4 |
| realtime | sonnet | 0 (0) | 0 | 0 | 84 | 15 | 6 |
| realtime | opus | 0 (0) | 0 | 0 | 79 | 16 | 5 |
| jobs | sonnet | 2 (**2**): `pgjobs.Kind(...)`, `pgjobs.Cron(...)` | 0 | 1 | 179 | 33 | 4 |
| jobs | opus | 0 (0) | 0 | 0 | 231 | 35 | 3 |
| **all** | **sonnet** | **2 (2)** | **0** | **5** | **724** | | **27** |
| **all** | **opus** | **0 (0)** | **0** | **0** | **793** | | **21** |

Code lines are `main.go` without blank and comment lines; framework names are distinct exported names of the core and the modules spelled in `main.go`. The first study's Sonnet wrote 731 lines with 4 failing rounds, 1 compile error from a guessed name and 3 refusal messages.

## Verdict against the v0.1.0 target

**Opus meets the target; Sonnet does not, on one clause, in one program.**

- **No compile error from a guessed name**: met by Opus (no compile error at all in six programs); **not met by Sonnet**, whose `jobs` failed to build on `pgjobs.Kind(queue, name, handler, opts)` and `pgjobs.Cron(queue, name, spec, args, handler)`. Both are methods (`Queue.Kind`, `Kind.Cron`); its log says it wrote them "from a half-remembered sketch rather than from the doc I had just read", and fixed both in one round from `go doc` it had already read.
- **Every refusal fixed in one round from its message alone**: no agent met a Registration refusal, so this clause was not exercised. It is met only vacuously, and this run is no evidence about the refusal messages; the first study's three, and D2's rewrite, remain the evidence there.

**The guess has the shape of the first study's.** `cache.Remember(c, ...)` there, `pgjobs.Kind(q, ...)` and `pgjobs.Cron(...)` here: a method of a generic type written as a package function taking the receiver first, which is the usual Go shape when a method cannot be generic. Go 1.27 has generic methods, and this repository uses them; Sonnet twice reached for the older shape, Opus never. `pgjobs` makes it likelier: `Kind` is also the name of the type the method returns, so `pgjobs.Kind` is a real name and the compiler says `cannot use generic type pgjobs.Kind without instantiation`, not "undefined". By the plan's rule, a guess is a defect of `API.md` when it recurs in both models; this one recurs in one model across two runs and not in the other, so it is a lead for the package docs (say at the top of `pgjobs` and `cache` that the call is a method, with the receiver, as `cache` now does after D4), not a reason for a second spelling.

## Findings, each checked against the tree

1. **R1, Sonnet `jobs`: methods guessed as package functions** (above). The `pgjobs` package doc's first example already calls `jobs.Kind(...)`; what it lacks is the sentence `cache`'s doc gained for D4. Owner: the docs of `modules/pgjobs`.
2. **R2, Sonnet `auth`, 3 rounds: the `bitetest` Client sends `Sec-Fetch-Site: same-origin` unless told not to, and the doc of `Client.Do` and `Request.Header` does not say so.** The agent sent `Cookie` and an unlisted `Origin` with no `Sec-Fetch-Site` and expected the 403 the `CSRF` doc promises; it got the policy's 401, and logged the discrepancy as unresolved. I reproduced it and read the cause: the CSRF middleware is right (`csrf.go`: an unlisted Origin without `Sec-Fetch-Site` is refused), but the Client's default header was still sent, so the request was same-origin. The default is documented on `bitetest.New` ("remove the field with `WithHeader("Sec-Fetch-Site", "")`"), not on `Do` or `Request.Header`, where an agent writing a request by hand looks. Not a security defect; a doc one, cheap to close.
3. **R3, Sonnet `crud`, 1 round: `bitetest.New` starts the app's Components**, so a test that builds the app with a managed pool to an unreachable database fails at start-up. `go doc bitetest.New` says so ("runs the app's Check, starts its Components, serves"); the agent read a shorter summary and missed it, and the start-up error named the pool and the cause, so it fixed it in one round. No change needed.
4. **R4, Opus `jobs`, no round lost: `pg.Tx` hands its function a `pg.DB`, and `pgjobs.Job.Complete` takes a `pgx.Tx`**, so the documented "complete the job in the handler's own transaction" cannot be written with the module's own transaction helper; Opus saw it in the signatures and used `db.Begin`. A lead for `pgjobs` (take a `pg.DB`, or say in `Complete`'s doc to begin with `Pool.Begin`).
5. **R5, Sonnet `crud`, one lookup: the `pgtest` doc's example uses `migrate.FS` without saying it is `github.com/nevindra/bites/migrate`**; the agent guessed `modules/pgmigrate/migrate` and `go doc` corrected it before it compiled anything.
6. **The broker gap notice has no clock**, as the roadmap already lists: Opus wrote `at` with `time.Now()` and said why.

## What was done, 2026-12-06

- **The maintainer decided the miss does not block v0.1.0**: one shape, one program, one model, fixed in one round from `go doc` already read, against a target met by the other model.
- **R1**: the `pgjobs` package doc and its reference page say that every call is a method, that `pgjobs.Kind` is the type `Queue.Kind` returns, and how `Cron` is called.
- **R2**: the docs of `bitetest.Request.Header` and `Client.Do`, and their reference headings, say the Client sends `Sec-Fetch-Site: same-origin` unless the request sets it, and how to send a cross-site request or none.
- **R4, decided: the signature stays.** `Job.Complete` and `Job.Fence` keep `pgx.Tx`, so a pool given by mistake does not compile (principle 2: a mistake the types can make unwritable is). Taking a `pg.DB` would let `pg.Tx` be used, but would also accept a pool and turn that mistake into a run-time one. Their docs and reference headings now say to begin `tx` with `Pool.Begin`, and why `pg.Tx` does not fit, as the background-jobs guide already shows.
- **R5**: the `pgtest` package doc and the `pgtest.Migrate` heading name `migrate` as `github.com/nevindra/bites/migrate`.
- A third run, if one is ever wanted, should start the agents outside the repository so `CLAUDE.md` is not in their context, and include tasks that meet a refusal on purpose, since this run exercised none.
