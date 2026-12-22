# A Set and a refresh beside a sign-out everywhere

**SessionRevoke.tla models the requests on one owner's stored sessions beside `Sessions.RevokeOwner`, so that a revoke brings back no session and a refresh never sends the cookie of an ended one ([ADR 0056](../../docs/adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 20e879f (2026-12-23)

Read again for the change that logs a session that does not decode into its type and a cookie no key opens: `Sessions.load` hands `fill` the time it already read, and what it loads is as before.

Verified against the working-tree change of issue #42 (the commit holding it does not exist yet; move the line above to it). The change is the rules the spec holds: `RevokeOthers` after a `Set` keeps the loaded id, and a refresh is made after the handler.

Sources: `session/session.go` (Sessions.load, Sessions.after, Sessions.refresh, Sessions.settle, Sessions.save, Session.RevokeOthers, Sessions.RevokeOwner)

## What it models

One owner with two sessions: s0, the browser's, and s2, another device's. W loads s0, `Set`s it (saved as s1) and may call `RevokeOthers` after the `Set`. R loads s0 when it is due for a refresh. `RevokeOwner` runs at any moment. Each action names the code it stands for:

| Action | Code |
|---|---|
| `WStart`, `RStart` | `Sessions.load`: the Provider of `Session[T]` opens the cookie and loads the row |
| `WRevokeOthers` | `Session.RevokeOthers` after a `Set`: `Store.Load` of the id it keeps, then `Store.DeleteOwner` |
| `WSave` | `Sessions.after` and `Sessions.save`: `Store.Renew` of the loaded id |
| `WSettle` | `Sessions.settle`: the old id is deleted as the answer's head takes the new cookie |
| `RAfter` | `Sessions.after` and `Sessions.refresh`: `Store.Touch`, and a cookie only when it found the row |
| `Revoke` | `Sessions.RevokeOwner`: `Store.DeleteOwner` with an empty `keep` |
| `Deliver` | the network: an answer reaches the browser |

The properties:

- `RevokeHolds`: once `RevokeOwner` returned, no request that loaded a session before it leaves a row behind.
- `NoStaleRefresh`: no answer leaves the server with the refreshed cookie of a session that has ended.
- `BrowserSignedIn`: with no revoke, the browser ends with a cookie that opens. It does not hold (below).

## What it leaves out

- **A sign-in beside a revoke.** A `Set` on a new session has no old id to look for, so it makes a session. The Provider of the User refuses a disabled User.
- **Postgres's snapshot.** `DeleteOwner` is one step here. A `DeleteOwner` whose statement began before a `Renew` committed does not see the new row (ADR 0056).
- **A session with no Store**, which cannot be revoked.
- **An answer that fails** after a `Set`, whose new row is deleted and old one kept (`Sessions.settle`, held by tests in `session`).
- **The two statements of `RevokeOthers`**, its `Load` and its `DeleteOwner`: a revoke between them leaves the delete nothing to keep, which `RevokeHolds` already allows.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SessionRevoke.cfg` | ok | quick | `RevokeHolds`, `NoStaleRefresh`; plants `KeepsLoadedId`, `RenewChecks`, `RefreshAfterHandler`; 83 distinct states |
| `FlightRace.cfg` | violation `BrowserSignedIn` | quick | the accepted race: an answer overtakes another on the network |

## Calibration

- `KeepsLoadedId = FALSE` (`RevokeOthers` after a `Set` deletes the loaded id too, and the save looks for nothing) fails `RevokeHolds`: `RevokeOthers`, `Revoke`, `WSave` writes s1. It was the code until issue #42.
- `RenewChecks = FALSE` (the save of a `Set` is a `Save`) fails `RevokeHolds`.
- `RefreshAfterHandler = FALSE` (the session slides when it loads) fails `NoStaleRefresh`. It was the code until issue #42.

## Conformance

`conform_test.go` serves the real app with a store of its own, holds each handler and the store's `Delete` of the old id, and records the store's rows and what each answer carried. It drives the model's run for each plant, and 40 seeded random orders.

## How to run it

```sh
cd specs && go test ./session-revoke/... && go test -run Configuration .
cd specs && go run ./cmd/mutate session-revoke
```
