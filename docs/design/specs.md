# Specs

**How a rule that several actors keep together is held true: a small TLA+ model checked in every order, calibrated on bugs planted on purpose, and the real code checked against it by conformance and by mutation.**

**Guide:** none · **Reference:** none (the tooling is in [`specs/`](../../specs/README.md))

## Overview

A test checks the orders someone wrote. The bugs of a job queue, a lease, a lock or a socket are orders nobody wrote: two claims that each read a key as free, a lease that runs out between a check and a commit. A spec is a model of the steps that interleave, checked by everystate in every order at small bounds, and tied to the code so it cannot drift.

```text
specs/<rule>/
  <Name>.tla          the model: one variable per piece of state, one action per step that interleaves
  *.cfg               each opens with its header: expect, tier, why, plant
  README.md           what is modelled and left out, results, calibration, "Last verified", "Sources"
  mutations.json      for each plant, the edits that take its guard out of the code and the test that must fail

go test ./...  (in specs/)      every folder complete, every config gives its expected result,
                                every plant breaks a property, a modelled function changed => its spec changed
go test ./pgjobs-lease          conformance: the real code driven through each planted run, recorded, checked
go run ./cmd/mutate <rule>      each planted bug brought back into the code: its test must fail
```

## Rules

1. **A change to a rule kept by more than one actor writes or keeps its spec.** Instances, workers, transactions, a socket and its frames, a retry, a lock or a lease; a change with none of these needs no spec. [ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)
2. **A spec is calibrated before its clean result counts**: it fails on a bug planted on purpose (a plant, a constant TRUE in the code whose FALSE takes a guard out) and, where there is one, on a race the design accepts (a configuration expecting its violation, with why). The tests refuse a folder with neither, and fail a plant that breaks nothing.
3. **A violation is classified before anything changes**: real, a mistake of the model, or an accepted race. A property or a model is never weakened to get a pass.
4. **The code is checked against the spec.** Conformance drives the real code through each planted run and through seeded orders, records the spec's variables from the code's own state, and checks the recording with `everystate conform`; steps inside a SQL statement are played with a transaction the test holds open. Each plant has a mutation of the code whose test must fail, run by `go run ./cmd/mutate`.
5. **A spec moves with its code.** A change to a function its `Sources` names, with nothing changed in its folder, fails the tests until the spec is read again and `Last verified` moves.
6. **The specs are a module of their own**, so the core stays standard-library-only and no module's `go.mod` gains a requirement for its tests. The checker is pinned in `specs/package.json`.
7. **An application puts a bites module into its own model through what the module exports**: for `pgjobs`, `Work` on a goroutine per run, a handler held on a channel, the test's clock past the lease, and a `Client` with no kinds as the rescue ([Background jobs](../guide/background-jobs.md)).

## Decisions

| ADR | What it decides |
|---|---|
| [0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md) | a rule kept by several actors has a TLA+ spec, calibrated, checked by conformance and mutation, and kept with its code |
| [0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md) | the job queue whose lease, fence, pause and per-key limit are the first three specs |

## Open questions

- **The rules of the core that several actors keep have no spec yet**: a Topic's delivery across instances through a `Broker`, a socket's send queue against its close, the shutdown's drain against a request in flight, an idempotency key's first answer against its replay. Each gets one with the next change to it, as rule 1 says, not all at once.
- **The conformance of `Client.Work` drives no heartbeat**; the heartbeat is checked by the model only.
- **CI**: there is none in this repository yet, so `go test ./...` in `specs/` and the mutations are run by hand with each change to a spec's code, and their output is quoted in the change.
