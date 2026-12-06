# Engine, trade budget, limits, routing, principles, new application

Agent report, at `485e7ec`. Its probe ran in a scratchpad against the core with `GOWORK=off`. These are claims to verify before fixing, not decisions.

1. **[MUST-FIX] [high] `"/"` under a Group silently makes a catch-all.**
   - **What happens:** `users := app.Public().Group("/users"); users.Get("/", list)` registers `GET /users/`, which ADR 0018 makes an anonymous rest wildcard.
   - **Evidence:** a probe confirmed `/users/7/anything` answers 200 from `list` and `/users` is a 404. Nothing is refused or warned.
   - **Why it matters:** agents coming from chi, gin or echo write exactly this, and `docs/guide/routing.md:166` teaches `r.Get("/", root, page...)` 80 lines after warning against it. ADR 0018 keeps the trailing `/` for ServeMux fidelity, but principle 1 outranks familiarity, and the anonymous wildcard is a second spelling of `{rest...}`.
   - **Fix:**
     - Refuse a typed route pattern that ends in `/`; `stdhttp.Handle` can keep it. The message offers `{$}`, `{rest...}` or `""` under a group.
     - Document `""` as the spelling of a collection root. `examples/shop/catalog/app.go:153` uses it, and neither routing page mentions it.

2. **[MUST-FIX] [high] `Timeout` replaces a successful late answer with a 503.**
   - **What happens:** `timeout.go:24-30` and ADR 0032 answer a 503 "whatever it returned" once the deadline passes. A POST that committed and returned 201 after the deadline is reported as 503.
   - **Why it matters:** clients and proxies treat a 503 as retriable, so writes are duplicated. That is the hidden trap principle 2 forbids. ADR 0032's rejected list weighs only answering early, not this.
   - **Fix:** once the handler returns a non-error answer, send it and log the overrun at Warn. Answer 503 only when the handler returned an error or nothing. Consider 504, or a distinct problem type, so a client can tell a timeout from the drain's or `limit.Concurrency`'s 503.

3. **[MUST-FIX] [high] Tenant-in-path APIs have no safe shape.**
   - **What happens:** `router.go:78` refuses any wildcard in a `Group` prefix, so `/orgs/{org}/...` cannot be a Router. A policy or Provider also cannot read `path` (ADR 0102, ADR 0023:31).
   - **Why it matters:** every handler under `/orgs/{org}` must re-check membership itself, and one that forgets is broken object-level authorization (OWASP API #1). Nothing catches it. ADR 0023:41 rejected route model binding as "saves one line"; here the check is a safety guarantee across every route.
   - **Fix:** allow wildcards in a group prefix. A Provider or policy declared on that Router may read only the prefix's `path` fields, which Registration knows every route under it has. Provide the resolved `Org` to handlers so nothing is loaded twice. The current refusal also gives irrelevant advice ("to give options to routes that share no prefix ...").

4. **[WEAK] [high] No default limit on handler time, despite "every limit on by default".**
   - **What happens:** `limits.md` lists head, body, handshake, idle and write timeouts, but nothing bounds a handler's running time. A handler blocked on Postgres (the reference workload, ADR 0002) holds its goroutine and pool connection until the client leaves.
   - **Evidence:** `Timeout` is opt-in per route. It is absent from `limits.md`, the guide's limits table and the start-up log, and the skeleton sets none.
   - **Why the ADR does not stop it:** ADR 0032's argument ("a deadline never silently covers a 404") is met by a per-route default rather than an app middleware.
   - **Fix:** add `Limits.HandlerTimeout`, for example 30 s, applied to every typed route that states none. Log it as `default` or `custom` per route, as `BodyTimeout` is. A stream stays bounded only until it is returned, as today.

5. **[MUST-FIX] [med] `new-application.md` rule 5 states the rejected test setup.**
   - **What it says:** tests run "on their own transaction (`pgtest.Begin`) of a database made afresh from `TEST_DATABASE_URL`".
   - **What is true:** ADR 0103:14 and `cmd/bites/templates/main_test.go.tmpl:20-26` use `pgtest.Open` and `BITES_PG_URL`, and the page's own diagram agrees. ADR 0103:46 lists the transaction-per-test form as rejected.
   - **Fix:** rewrite the rule from ADR 0103:14.

6. **[MUST-FIX] [med] The skeleton's tests skip invisibly, so an agent sees "ok".**
   - **What happens:** without `BITES_PG_URL`, `pgtest.Open` calls `t.Skip` (`modules/pg/pgtest/pgtest.go:48`), and `go test ./...` without `-v` prints only `ok`. AGENTS.md says the tests skip "saying so", but nothing reaches the agent.
   - **Fix:** have the skeleton's `TestMain` print a banner to stderr (shown without `-v`) naming how many database tests were skipped and what to set. Alternatively, have `pgtest.Open` fail when `CI` is set.
   - **Not what ADR 0103 rejected:** 0103:49 rejected a separate skip variable or a fake database, and this is neither.

7. **[MUST-FIX] [med] `engine.md` is stale and contradicts ADR 0025 on forwarded headers.**
   - **Stale:** its open question says "the forwarded host and prefix ... are not read". `PublicHost`, `PublicPrefix` and `PublicURL` are built (`proxies.go:249-329`, ADR 0025:15-31, with an ADR 0003 row).
   - **Contradicts:** rule 11 lists `Forwarded` among headers "not read from an address the application did not list", implying listed addresses' `Forwarded` is read. ADR 0025:31 says `Forwarded` is never read.
   - **Fix:** correct both. Add `TrustedProxies.ForwardedHost` and `ForwardedPrefix` to rule 11, and link ADR 0119 (`Options.Hosts`, 421), which no engine or routing page mentions.

8. **[WEAK] [med] Forwarding headers from an untrusted peer are ignored in silence.**
   - **What happens:** behind a load balancer with `TrustedProxies` unset, every `ClientAddr` is the balancer's. The skeleton's `limit.Rate` by address (600 a minute) then limits all clients as one.
   - **What catches it today:** only the skeleton's `check` command, and only an unset value (`check.go.tmpl:83`). Nothing catches a wrong range, or an app not built from the skeleton. Principle 2 says nothing is ignored in silence.
   - **Fix:** log one rate-limited Warn the first time an `X-Forwarded-For`, `X-Real-IP` or `Forwarded` arrives from an untrusted peer, naming the peer and `Options.TrustedProxies`.

9. **[WEAK] [med] The plain idle-memory gate is too loose to catch a regression.**
   - **The bound:** `idle_test.go:61` holds parked plain connections to 1,400 B against 894 B measured (ADR 0003), so a 56% rise passes. The TLS and WebSocket bounds sit about 20% and 10% over their measurements.
   - **Stale comment:** it still cites 1,170 B and the removed `WithoutParking`, now `Options.NoParking`.
   - **Coverage:** the test skips under `-short`, `-race` and off Linux (`idle_test.go:130`), so only a non-race Linux run holds it.
   - **Fix:** tighten the ceiling to about 15% over the current number, as the other two are, and make sure CI has a job that runs it.

10. **[WEAK] [med] Rolling deploys drop requests by default.**
    - **The gap:** `ShutdownDelay` defaults to 0 (`app.go:292-295`), and the skeleton never sets it (grep of `cmd/bites/templates` is empty). The listener closes before Kubernetes or the balancer removes the endpoint.
    - **The race:** after the delay, idle keep-alive connections close at once (ADR 0029:3). A balancer sending on a pooled connection gets resets and 502s.
    - **Fix:**
      - The skeleton reads `APP_SHUTDOWN_DELAY`, default 5 s, and `check` flags 0.
      - During the delay, every answer carries `Connection: close`, so pooled connections retire cleanly before the idle close.

11. **[WEAK] [med] `/livez` is not answered while a start-up migration runs.**
    - **What happens:** Components migrate after bind and before the first accept (ADR 0079:24), so a long migration leaves probes hanging. A liveness probe without a start-up probe kills the pod mid-migration, in a loop.
    - **Why the ADR does not stop it:** ADR 0079:116 rejects accepting early because a route could be served before its Component exists. That reason does not cover answering only the health paths: live 200, ready 503, and a 503 with `Retry-After` for everything else.
    - **Fix:** do that, or ship deploy guidance in the skeleton with a `startupProbe`.
    - **Also reconsider:** ADR 0113's "no separate migrate command". Teams that run a migration as a pre-deploy job cannot today.

12. **[WEAK] [med] `context.Cause(ctx)` silently gives the wrong cause.**
    - **What happens:** engine rule 3 says `context.Cause` cannot see `ErrClientGone`, and only `bites.Cause` reads it. The stdlib idiom an agent writes first therefore returns plain `context.Canceled`, with no error.
    - **Why it matters:** principle 1 asks that an agent's first try be right.
    - **Fix:** ship an analyzer that flags `context.Cause` on a handler's context, run by the skeleton's `go vet` step or by `bites mcp`. Open the `ErrClientGone` doc comment with the rule.

13. **[DEEPEN] [med] A 404 says nothing about near misses.**
    - **What happens:** `app.go:902` answers `problem(ex, 404, "")`. Trailing-slash and case mistakes are the commonest routing bugs, and redirects are a not-goal (roadmap:90).
    - **Fix:** on the error path, which is not budgeted, log at Debug and put the hint in `bitetest`'s failure text: "no route GET /users/; GET /users exists". Keep it out of the client's answer, which would disclose routes.

14. **[DEEPEN] [med] The configuration users actually run has no performance row.**
    - **What is measured:** ADR 0003 and ADR 0032 measure each middleware alone. Timeout costs 7.9 to 9.0% of throughput and AccessLog 17.7 to 20.5%, with p99 up 20 to 32% for each.
    - **What is not:** the skeleton stacks RequestID, SecurityHeaders, `limit.Rate` and AccessLog, plus CSRF with `-auth`. By ADR 0003's own rows that is at least 3 allocations, and the combined throughput and p99 are unmeasured.
    - **Fix:** add a "generated app" row (allocations, throughput, p99) to ADR 0003 and to `bench/`, so the headline 2 is not mistaken for what an app gets.

15. **[WEAK] [low] `GoAwaySpread` is named after HTTP/2.**
    - **What it does:** it spreads WebSocket Close 1001 frames (`app.go:308`). HTTP/2 is on the roadmap (item 15), where GOAWAY means something else.
    - **Fix:** rename it before v0.1.0, for example to `WebSocketCloseSpread`.

16. **[WEAK] [low] `engine.md` carries rules that are not about the engine.**
    - **What is misplaced:** rules 13 to 15 (Cron, pgjobs, no event bus) and their ADRs (0092, 0095, 0112) are not in the page's subtitle. An agent looking for jobs will not look under "engine".
    - **Fix:** move them, with the `Manage`/Task part of rule 9, to a "background work" design page.

17. **[WEAK] [low] `routing.md` rule 3 reads as contradicting ADR 0018 on method-less patterns.**
    - **The page:** "a more specific method pattern beats" a method-less one.
    - **ADR 0018:** a pattern more specific on path but less specific on method conflicts and is refused. Its example is pprof under `/debug/` beside `GET /`.
    - **Fix:** state both halves, with the example.

18. **[WEAK] [low] `routing.md` rule 1 says conflicts "panic at Registration".**
    - **What happens:** `Check` recovers each conflict into `RegistrationErrors` (`router.go:404-420`), as rule 6 says.
    - **Fix:** write "is refused by `Check`", so an agent does not wrap route calls in `recover`.

19. **[DEEPEN] [low] No per-address connection cap and no maximum connection age.**
    - **The gap:** `MaxConns` is 90% of the file-descriptor limit and is shared. One source address can hold about 64k idle slots, for 60 s each, with no other bound.
    - **The balancer problem:** behind an L4 balancer, long-lived keep-alive connections never rebalance to new pods.
    - **Fix:** consider `Limits.MaxConnsPerAddr`, and a jittered maximum connection age that closes with `Connection: close`. Neither is on the roadmap.

20. **[DEEPEN] [low] Decide module versions in `bites new` before the tag.**
    - **The gap:** `cmd/release` tags the core and every module with one version. `bites new` lets `go mod tidy` pick the latest, which can pull a newer core than the docs `bites mcp` serves.
    - **Fix:** `bites new` writes each module at the binary's version. That closes `new-application.md`'s open question.

21. **[WEAK] [low] The engine page argues from one application.**
    - **What it says:** its pgjobs open question justifies future work by "an Athena worker", one application.
    - **Why it matters:** principles rule 4 says a design is argued from the general case, never from one application's port.
    - **Fix:** rephrase it as the general need, keeping the trigger.

**Checked and holding as claimed:**
- the refusals:
  - 12 methods;
  - `MaxBody(0)`;
  - negative `Limits` fields;
  - `NextProtos`;
  - missing `ClientCAs`;
  - a `/0` trusted prefix;
  - `Group` prefix shape;
- the 2-allocation budget tests;
- `TestARequestContextNobodyDerivesFromIsOneSmallObject` (in `internal/reqctx`);
- conflicts collected by `Check`;
- the skeleton's `APP_TRUSTED_PROXIES` check.
