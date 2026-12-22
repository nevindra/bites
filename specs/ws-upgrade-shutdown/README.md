# A WebSocket handshake beside a Shutdown

**WsUpgradeShutdown.tla models WebSocket handshakes that run while the server shuts down, so that a socket whose client could read the 101 is in the count Shutdown spreads the Close 1001 over, and every socket that opens is told to go ([ADR 0029](../../docs/adr/0029-shutdown-drains-and-then-closes.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 8f08497 (2026-12-18)

Read again for commit `ec63b12`, which packed `w.active` into `w.muFlags |= wsFlagActive`. The handshake ordering (`c.ws.Store(w)` and `c.state.Store(stWS)` before writing the 101, then setting `wsFlagActive` under `w.mu`) is unchanged, so the model is unchanged and `mutations.json` follows `w.muFlags |= wsFlagActive`.

Verified against the working-tree change of issues #33 and #34 (the commit holding it does not exist yet; move the line above to it). The change is the rule the spec holds: the connection is a WebSocket before the 101 is written ([#33](https://github.com/nevindra/bites/issues/33) item 1).

Read again for the change of issue #196 (2026-12-23): `conn.upgraded` now gives back the whole state of the request's disconnect watch where it gave back its registration, after the 101 is written and before the socket is active. No step the model has moved.

Sources: `internal/engine/ws.go` (conn.upgraded), `internal/engine/server.go` (Server.stopAccepting, Server.Shutdown)

## What it models

Two handshakes and one Shutdown. Each action names the code it stands for:

| Action | Code |
|---|---|
| `Register(s)` | `conn.upgraded`: the connection's state becomes a WebSocket's, before the write |
| `Write(s)` | `conn.upgraded`: the 101 is written, and the client can read it |
| `Check(s)` | `conn.upgraded`: the closing flag is read after the 101; a socket that opens after the walk tells itself |
| `Stop` | `Server.stopAccepting`: the closing flag is set |
| `Walk` | `Server.Shutdown`: under the server's lock the WebSockets are counted and the window fixed, and each found is told to go |

Each property is an invariant:

- `SeenIsCounted`: a socket whose client could read the 101 before the walk is in the walk's count, so the window is sized for it and the log line counts it.
- `AllAreTold`: once the walk and every handshake are done, every socket was told to go.

## What it leaves out

- **A 101 that cannot be written.** The connection stops being a WebSocket again and the socket is aborted; a walk in between counts a socket that never opens, and telling it to go does nothing. `TestASocketWhose101CannotBeWrittenNeverOpensAndIsNotLeftAsAWebSocket` holds it.
- **The Close itself.** A socket told to go before its 101 is out queues the frame and its close deadline starts once the 101 is written.
- **The request's earlier check of the flag**, which may refuse the upgrade, and the spread of the delays over the window.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `WsUpgradeShutdown.cfg` | ok | quick | two handshakes; plants `RegisterBeforeWrite`, `ReadsFlag`; 113 distinct states |

## Calibration

- `RegisterBeforeWrite = FALSE` (the connection becomes a WebSocket after the write) fails `SeenIsCounted`.
- `ReadsFlag = FALSE` (a handshake does not read the flag) fails `AllAreTold`.

## Conformance

`conform_test.go` serves the real app on a loopback listener. One run holds the write of the 101 after the client read it, starts the drain and reads the socket in Shutdown's log line: the run of the first plant. The other holds the handler, starts the drain, and reads the 101 and then the Close 1001: the run of the second. The mutations in `mutations.json` name the tests in `internal/engine` that must fail with each guard gone.

## How to run it

```sh
cd specs && go test ./ws-upgrade-shutdown/... && go test -run Configuration .
cd specs && go run ./cmd/mutate ws-upgrade-shutdown
```
