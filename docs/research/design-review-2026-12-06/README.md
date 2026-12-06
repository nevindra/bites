# Design review of docs/design, 2026-12-06

A critical review of every page under `docs/design/`, made at `485e7ec` by four agents. Each agent read a group of pages, the ADRs those pages link, and the code behind them. None of them changed a file.

The agents found 105 issues. After merging duplicates, 94 remain, listed below. Each group's own report keeps the full reasoning and `file:line` evidence:

| file | pages reviewed |
|---|---|
| [engine-routing-limits.md](engine-routing-limits.md) | engine, trade-budget, limits, routing, principles, new-application |
| [input-responses-openapi.md](input-responses-openapi.md) | request-input, typed-handlers, responses, errors, openapi |
| [security-middleware-websocket.md](security-middleware-websocket.md) | security, middleware-and-providers, websocket |
| [data-ops-testing.md](data-ops-testing.md) | database, migrations, caching, storage, http-client, observability, testing, specs, docs-tooling, README |

**What was verified, and how:**

- Four findings were checked by hand against the code, and all four hold:
  - JWT with empty `Issuers` and `Audiences` checks nothing (`modules/jwt/jwt.go:233`).
  - `PublicHost` answers the client's `Host` (`proxies.go:239`).
  - `storage.Serve` sets no `Content-Disposition` (`modules/storage/storage.go:603`).
  - The `required` refusal says "drop required" (`internal/wire/fieldrules.go:385`).
- The `Group("/users").Get("/")` catch-all was confirmed by the routing agent's probe.
- Everything else rests on the agents' reading of the code. Verify each item again before changing anything, and record the decision in its ADR as `CLAUDE.md` asks.

The reference in brackets after each item points to the group report and its item number: `E` engine, `I` input, `S` security, `D` data.

## A. Wrong design, to fix before the tag

**Security**

1. JWT `Issuers` and `Audiences` empty means nothing is checked, so with a shared JWKS a token issued for another app verifies. Require `Audiences`, with an explicit `AnyAudience` escape. [S1]
2. A cookie session does not require CSRF; a `SameSite=None` session with no CSRF in its chain is not refused. [S2]
3. `PublicHost` and `PublicURL` return the client's `Host` when `Options.Hosts` is nil, which allows password-reset link poisoning. `X-Forwarded-Host` is not checked against `Hosts` either. [S3]
4. `storage.Serve` serves an uploaded HTML or SVG file inline on the app's origin, which is stored XSS. Default to `attachment` plus `CSP: sandbox` outside a short list of safe types. [D2]
5. A socket outlives the credential that opened it: a JWT's `exp` is not enforced and `RevokeOwner` does not close sockets. [S4]
6. A Router's `Provide` can open a route an enclosing policy closed. [S5]
7. `APIKey` and `BearerToken` take one secret, so a key cannot be rotated without downtime. [S6]
8. Two `SecurityHeaders` in a chain send duplicate, broken headers, and `docsui`'s CSP blanks its page. [S7]
9. `auth.Attempt` lets anyone lock a victim's account. Key the limit on `email|address`. [S8]
10. `bites.Key` leaks through JSON, since it has no masking `MarshalJSON` or `MarshalText`. [S9]
11. An object in the path (`/orgs/{org}/...`) has no safe shape: a Group prefix cannot hold a wildcard, and no Provider or policy reads `path`. [E3, S19]

**Request, response and OpenAPI**

12. The `validate:"required"` refusal says "drop required", and dropping it loses the non-empty check. Name `min=1`. [I1]
13. `time.Duration` is decoded as integer nanoseconds from every source. [I2]
14. The `code` member of `WithCode` is not in the API document. [I3]
15. Some mistakes in the document panic at start, not in `app.Check()`. [I4]
16. The documented 400 schema does not match what the server writes. [I5]
17. `BadRequest` writes a 400 with no `errors` member, against the schema, and is a second way to write a 400. [I6]
18. A `Validate` method on a type nested in `Body` is skipped in silence. [I7]
19. A cookie name sent twice is a 400. [I8]
20. A list in a header does not follow RFC 9110 §5.3. [I9]
21. Several mistakes become a 500 after the handler's write has committed. [I10]
22. `Timeout` replaces a late success with a 503, so a client's retry duplicates the write. [E2, I11]

**Data**

23. Migrations at start run under the 30 s `statement_timeout` and `ComponentTimeout`, with no `lock_timeout`. [D1]
24. `CheckIndexes` advises a blocking `CREATE INDEX`, and the runner cannot run `CONCURRENTLY`. [D4]
25. `pg.DB` and `Pool` export `Exec`, `Query` and `QueryRow`, so the rule that no function takes SQL at the call is false. [D3]
26. `Migrate` runs DDL at every start, even after a deploy job applied the migrations. [D6]
27. The pool's default size is `NumCPU`, and the wait for a connection has no bound. [D7]
28. A job that crashes its process can crash 20 instances in turn. [D13]
29. `httpclient` sends a trace parent that nobody recorded. [D8]
30. `storage.S3` and `httpclient.Client` do not work together: the response cap, the timeout, and no idempotent retries. [D9]

**Process and documentation**

31. There is no CI, and database tests skip in silence, both in the repo and in the `bites new` skeleton. [D5, E6]
32. Rule 5 of `new-application.md` states the test setup that ADR 0103 rejected. [E5]
33. `engine.md` is stale on forwarded headers and contradicts ADR 0025. [E7]
34. The design pages disagree with each other: unknown query keys, quoting the client's value, `openapi.md`'s numbering, the SQLite runner, the README's ADR column, `SocketObserver`. [I22, D23, D26, D27]

## B. Weak

**Production defaults**

35. No default handler timeout. [E4]
36. Forwarding headers from an untrusted peer are ignored in silence. [E8, S13]
37. `ShutdownDelay` defaults to 0, so rolling deploys drop requests. [E10]
38. `/livez` does not answer during a start-up migration. [E11]
39. A rate-limit store outage is a 500 on every request. [S14]
40. The password hasher's queue has no bound, and the bound is per `Hasher`. [S15]
41. `SendBudget` closes honest sockets, and there is no cap on sockets per client. [S16]
42. Topic subscriptions have no bound. [S21]
43. The idle-memory gate is too loose. [E9]

**Sessions and auth**

44. A sliding session has no absolute lifetime. [S10]
45. A `Set` in flight can bring back a revoked session. [S11]
46. Personal answers carry no `Cache-Control: private, no-store`. [S12]
47. The WebSocket Origin check ignores the scheme. [S18]
48. Session sealing uses the raw key with random nonces. [S22]
49. The generated sign-up reveals which emails exist. [S24]
50. The documented per-user rate limit is the wrong shape. [S20]

**Errors and handlers**

51. `context.Cause` silently returns the wrong cause. [E12]
52. `InvalidAt` locations are not checked, although D7 says they are. [I12]
53. `Invalid(&in.X)` in a handler is a 500. [I13]
54. `InternalServerError` leaks its message to the client. [I14]
55. A 5xx found in the error chain is not logged. [I15]
56. An `any` output becomes `{}` in silence. [I16]
57. `bites ts` types `int64` as `number`. [I17]
58. Unknown query keys are ignored by default. [I18]
59. An undeclared error status drifts from the document with no warning. [I19]
60. `return nil, nil` gives a 200 `null`. [I20]
61. Doc comments still name retired rule methods. [I21]
62. The ADR 0049 example uses 422. [I23]
63. ADR 0032 is stale, and `Timeout` on a Stream can now be refused. [S23]

**Data**

64. `Forget` can lose to a running `Remember`, and the `Store` interface freezes at v0.1.0. [D10]
65. A failed cache `Set` throws away the computed value. [D11]
66. A field added to a cached type reads as zero from old entries. [D12]
67. SQLite's `synchronous=NORMAL` can lose acknowledged commits, and ADR 0122 does not say so. [D14]
68. The migration checksum hashes raw bytes, so a CRLF change refuses the start. [D15]
69. Nothing is said about PgBouncer or managed poolers. [D16]
70. A second database cannot use declarations. [D17]
71. Constraint errors are told apart by English message text. [D18]
72. A statement timeout is an anonymous 500. [D19]
73. `pgtest`'s search path falls through to `public`. [D24]
74. Module reference pages are not held by a test. [D25]

**Names to change before the tag**

75. `GoAwaySpread`, to something like `WebSocketCloseSpread`. [E15]
76. `Options.WebSocketOrigins`, to `Options.Origins`. [S17]
77. `routing.md` rules 1 and 3 are worded wrong, and `engine.md` holds rules that are not about the engine. [E16, E17, E18, E21]

## C. Features to deepen

78. A `modules/oidc` for OAuth 2 and OIDC sign-in. [S25]
79. A second factor and re-authentication. [S26]
80. Changing a password and changing an email. [S27]
81. Security events and audit hooks. [S28]
82. Presence and resume for realtime. [S29]
83. A ticket for browser token auth on sockets. [S30]
84. `SignedBody` for webhooks. [S31]
85. Application and runtime metrics. [D20]
86. A retry budget in `httpclient`. [D21]
87. Migration tooling: baseline, dry run, DDL lint. [D22]
88. A connection cap per address and a maximum connection age. [E19]
89. An enum declared once on its type. [I24]
90. A decimal or money type. [I25]
91. `DELETE` with a body, and `MaxFields` per route. [I26]
92. 404 near-miss hints in the log and in `bitetest`. [E13]
93. A performance row for the generated app's middleware stack. [E14]
94. `bites new` writes module versions matching the binary. [E20]

## Suggested order

1. **Wave 1, before the tag.** Fix security and the API shape that is hard to change once used: 1–10, 12–17, 22, 64 and 75–76.
2. **Wave 2.** Fix data and ops: 23–31 and 67.
3. **The rest.** Place it on the roadmap by tier.
