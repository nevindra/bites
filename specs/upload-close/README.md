# The end of a request whose handler left a goroutine reading the body

**UploadClose.tla models a handler that returns while a goroutine it started reads the request's body, so that a connection that carries on starts the next request exactly after the body, and the answer never waits for a read that waits for the client ([ADR 0044](../../docs/adr/0044-the-body-type-decides-how-a-body-is-read.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fe014b4 (2026-12-18)

Written with the change that made the rule hold, which is the commit after the one above: the code before it had neither `DecidesUnderLock` nor `StartRechecks`.

Sources: `internal/engine/upload.go` (Multipart.start, uploadSource.Fill, Multipart.lockKick, Exchange.finishUpload)

## What it models

One goroutine that reads the body in pieces, and the connection's goroutine from the handler's return to its decision about the connection. The body is two bytes, of which the client sent none, one or both.

| Action | Code |
|---|---|
| `Enter` | `Multipart.ReadRaw`, `Next`, `ReadPart`: the upload's lock, then the check that it is open |
| `Start` | `Multipart.start`: the first read marks the body begun and sets the body's deadline |
| `Recheck` | the end of `Multipart.start`: closed is looked at again |
| `Read` | `uploadSource.Fill`: the bytes that arrived, or an error once the deadline is past |
| `Return` | the handler returned |
| `Close`, `Try`, `Wait` | `Multipart.lockKick`: closed is stored, then the lock is taken, or the deadline is moved to the past and the lock waited for |
| `Decide` | `Exchange.finishUpload` under the lock, with what `conn.handle` makes of it: a body never begun is skipped whole, a body read to its end needs nothing, any other closes the connection |

Each property is an invariant:

- `NextStartsAfterTheBody`: a connection that carries on has passed exactly the body, so no byte of the next request is skipped and none of the body is read as a request.
- `AnswerNotHeld`: the connection never waits for a read that waits for the client under a deadline that is not in the past.
- `NothingReadAfterTheEnd`: no byte is taken from the connection once it decided.

## What it leaves out

- **A multipart body's window and its closing delimiter.** An `Upload` goes through the same `start` and `Fill`; the drain of the epilogue is the connection's own read.
- **A chunked body**, which is never skipped: a connection whose chunked body was not read to its end is closed.
- **The body's timeout**, which ends a read that nobody cut short.
- **The disconnect watch**, whose reader goroutine is stopped before the first read and started after the last (`holdBody`, `releaseBody`).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `UploadClose.cfg` | ok | quick | plants `DecidesUnderLock`, `StartRechecks`, `KicksReader`; 237 distinct states |

## Calibration

- `DecidesUnderLock = FALSE` (whether the body was begun is read before the lock is held) fails `NextStartsAfterTheBody`.
- `StartRechecks = FALSE` (a first read does not look at closed after it set the deadline) fails `AnswerNotHeld`.
- `KicksReader = FALSE` (the deadline is not moved when the lock is taken) fails `AnswerNotHeld`.

## Conformance

`conform_test.go` serves the real app, with a `BodyReader` route, on a loopback listener. One run holds the first read at the clock it reads before it sets the deadline, until the handler has returned: the run of `StartRechecks`. One leaves a goroutine inside the socket's read: the run of `KicksReader`. Three hundred seeded runs let the return fall anywhere among the reads, and check what the goroutine took against whether the connection carried on. The order of `DecidesUnderLock` is a few instructions wide and is inside the engine, so `internal/engine/upload_test.go` holds it; the mutations in `mutations.json` name its tests.

## How to run it

```sh
cd specs && go test ./upload-close/... && go test -run Configuration .
cd specs && go run ./cmd/mutate upload-close
```
