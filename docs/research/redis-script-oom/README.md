# Which Lua scripts a Redis over its maxmemory still lets write

The question for `modules/redisidempotency` (ADR 0118): with `maxmemory-policy noeviction` and the server over its `maxmemory`, is a script refused, so a new claim can be `idempotency.ErrStoreFull` (a 503), and can the scripts that keep an answer and free a claim still run?

Run on 2026-12-05 at commit 60e3163 (working tree with the module uncommitted), on the development machine (Ryzen, Docker), shared with other agents' builds; no timing is measured, so the load does not matter. Servers: the `redis:7` image (`redis_version:7.4.12`), `valkey/valkey:8` (`valkey_version:8.1.12`) and `redis:6.2`, each started with `--maxmemory 3mb --maxmemory-policy noeviction`.

```sh
docker run --rm -d --name oom -p 127.0.0.1:56396:6379 redis:7 --maxmemory 3mb --maxmemory-policy noeviction
GOWORK=off go run . -addr 127.0.0.1:56396
```

## Results

Each server was filled with 100 kB values until a `SET` was refused, then its `maxmemory` was lowered with `CONFIG SET` to under what it used, so it stays over its limit (Valkey otherwise fell back under it once the refused `SET` was over, and a first run without this step saw every write pass there). A plain `SET` is refused after every script on every server, so each row was run over the limit.

| Script | Redis 7.4.12 | Valkey 8.1.12 | Redis 6.2 |
|---|---|---|---|
| no shebang, `SET` first | refused, OOM | refused, OOM | refused, OOM |
| no shebang, `DEL` first, then `SET` | wrote | wrote | wrote |
| `#!lua`, no flag | refused, OOM | refused, OOM | refused: `Error compiling script ... unexpected symbol near '#'` |
| `#!lua flags=allow-oom` | wrote | wrote | refused: the same compile error |

A script with no shebang is checked only at its first write command: `DEL` is not refused under OOM, and a script that has written is let finish, so a script whose first command is `DEL` writes past `maxmemory`. The claim script of the module starts with `DEL` when it claims, so without a shebang it was not refused. A shebang has the server decide for the whole script before it runs. Redis 6.2 cannot read a shebang at all.

## What the module does with it

The claim script starts with `#!lua` and is refused over `maxmemory` (`ErrStoreFull`, a 503 that runs nothing); the complete and release scripts start with `#!lua flags=allow-oom`, so the answer of work that was done is kept and a claim is freed even then. A shebang needs Redis 7.0 or Valkey 7.2 or later, so `Store.Check` loads the three scripts at start and a server that refuses them stops the start with an error naming the versions (seen on Redis 6.2: `redisidempotency: the server refused to load the store's Lua scripts: ERR Error compiling script (new function): user_script:1: unexpected symbol near '#': they declare flags with a shebang, which needs Redis 7.0 or Valkey 7.2 or later, so upgrade the server or use pgidempotency`). The module's tests pass against `valkey/valkey:8` as against Redis 7.4.
