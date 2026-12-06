# Security, middleware and providers, WebSocket

Agent report, at `485e7ec`. These are claims to verify before fixing, not decisions.

**What checked out in code:** CORS, the CSRF origin logic, the session cookie attributes, JWT algorithm pinning and the WebSocket inbound limits.

**How the items are marked:** MUST-FIX means the agent read the code at the cited line. Items resting on knowledge of other frameworks say so. Findings about the shape of the API are ranked above additions.

1. **[MUST-FIX] [high] The JWT verifier skips `iss` and `aud` when they are not configured.**
   - **Evidence:** `modules/jwt/jwt.go:233-240`. With `Issuers` or `Audiences` empty, nothing is checked. ADR 0062:19 notes only that "the doc comment says what that accepts". security.md:44 says "any of which is accepted" without saying an empty list checks nothing.
   - **Why it matters:** with a shared JWKS (Auth0, Entra, Google, Cognito), any token the provider issued for any other app verifies. That breaks principle 2.
   - **Fix:**
     - Make `Audiences` required, and `Issuers` required with `JWKS`, with an explicit `AnyAudience: true` escape.
     - Consider an optional `typ` check (`at+jwt`, RFC 9068), so an ID token is not accepted as an access token.

2. **[MUST-FIX] [high] Cookie sessions do not require CSRF.**
   - **Evidence:** `NewSessions` (`session.go:323-438`) never checks for CSRF, and `CSRF` is referenced nowhere in the core outside `csrf.go`. `SameSite=None` is refused only together with `NotSecure` (`session.go:383`).
   - **Why it matters:** the roadmap's not-goals say the frontend is a separate program. An agent with a cross-site SPA sets `SameSite=None` and gets a session open to CSRF. ADR 0057:45 itself rejects "SameSite cookies alone".
   - **Fix:** `Check` refuses a state-changing route that reads `Session[T]` or `T` with no `CSRF` in its chain. Allow that only for `SameSite=Strict`, or behind an explicit opt-out that can be found with grep.

3. **[MUST-FIX] [high] `PublicHost` and `PublicURL` return the client's `Host` when `Options.Hosts` is nil.**
   - **Evidence:** `proxies.go:239-248`. ADR 0101:14 tells apps to pass signed links to `PublicURL`. `X-Forwarded-Host` is still not checked against `Hosts` (security.md:35, :92). The template listens on `:8080` and sets no `Hosts`.
   - **Why it matters:** this is the classic poisoning of password-reset links.
   - **Fix:**
     - `PublicHost` answers only a host listed in `Hosts`, for `Host` and for `X-Forwarded-Host`.
     - `ForwardedHost` without `Hosts` is refused.
     - `ListenAndServe` warns when `Hosts` is nil, as Django's `ALLOWED_HOSTS` and Rails' `HostAuthorization` do.

4. **[MUST-FIX] [high] A socket outlives the credential that opened it.**
   - **What happens:** Providers run once, at the handshake. A 101 is not refreshed (ADR 0056:91), a JWT's `exp` is never enforced on an open socket, and `Sessions.RevokeOwner` does not close sockets.
   - **Dangling reason:** ADR 0047:138 points at ADR 0056's "What was rejected (owners)", but that section (0056:78-84) says nothing about sockets.
   - **Why it matters:** neither `examples/chat` nor the `bites new` template uses `SocketOwners`, so "sign out everywhere" leaves live sockets receiving private messages.
   - **Fix:**
     - A provided type states its expiry (an `ExpiresAt()` method), and the timer wheel closes the socket then (4001 or 1008).
     - `NewSessions` takes a `SocketOwners`, so `RevokeOwner` closes that owner's sockets.

5. **[MUST-FIX] [med] A Router's `Provide` can open a route that an enclosing policy closed.**
   - **What happens:** a replaced `User` Provider changes what the outer `Allow(isAdmin)` sees. The only signal is an Info log (`router.go:510`). ADR 0102:14 keeps this as a test device.
   - **Why it matters:** in production code it contradicts "can be closed further, never opened".
   - **Fix:** refuse replacing a type that an enclosing policy depends on, except through `bitetest`. The template's `session.Provide(a.SessionUser)` stays legal, because it replaces `User` and not the `Login` its policy reads.

6. **[MUST-FIX] [med] `APIKey` and `BearerToken` cannot be rotated without downtime.**
   - **What happens:** each takes one `Secret` (`policy.go:271`, `:312`). A wrong key is a 401 that does not wrap `ErrNoCredential`, so `AnyOf(APIKey(old), APIKey(new))` never reaches the second.
   - **Inconsistent:** `Sessions`, `Signer` and `Sealer` all rotate as key lists.
   - **Fix:** `APIKey(header string, key Secret, more ...Secret)`, comparing each hash in constant time, and the same for `BearerToken`.

7. **[MUST-FIX] [med] Two `SecurityHeaders` in one chain send duplicate, broken headers.**
   - **Evidence:** security.md:18 shows an app-level instance plus "a page Router's own". `SecurityHeaders` is a bare `MiddlewareFunc` that uses `AddHeader` and has no `Describe` (`secheaders.go:185-206`), so both sets go out.
   - **What breaks:**
     - The two CSPs intersect, so the page's looser policy never applies.
     - `Cross-Origin-Resource-Policy: same-site, same-origin` does not parse, which leaves no CORP at all.
     - Only the first HSTS counts.
     - `docsui`'s CSP (`docsui.go:74`) intersects with the default `'none'` and blanks the docs page.
   - **Also false:** middleware rule 1 claims every first-party middleware declares a `MiddlewareInfo`.
   - **Fix:** give it a `Describe` with a once-per-chain rule. A nearer instance either replaces the outer one (`SetHeader`) or is refused.

8. **[MUST-FIX] [med] `Accounts.Attempt` lets anyone lock a victim out.**
   - **What happens:** it charges `PerEmail` for every attempt, including correct ones (`modules/auth/auth.go`, `Attempt`). Five requests a minute keep any account locked. ADR 0104:31 considers only the guesser.
   - **Fix:** key the strict limit on `email|clientaddr`, as Laravel's ThrottlesLogins does, with a looser per-email cap behind it, and reset the pair on success. Charging before the lookup can stay, since it hides whether an account exists.

9. **[MUST-FIX] [med] `bites.Key` leaks through JSON.**
   - **What happens:** `Key` has `String`, `GoString`, `Format`, `LogValue` and `UnmarshalText`, but no `MarshalJSON` or `MarshalText` (`secret.go:86-101`). `Secret` masks itself (`secret.go:59`). A marshalled settings struct, debug dump or tool output prints the key as 32 numbers.
   - **Fix:** add masking `MarshalJSON` and `MarshalText`, tested beside `Secret`'s.

10. **[WEAK] [med] A sliding session has no absolute lifetime.**
    - **What happens:** with `RefreshAfter`, `MaxAge` counts from the last use (ADR 0056:45, :91). The template slides 30 days every 24 hours, so a stolen cookie lives as long as it is used. OWASP ASVS asks for an absolute timeout.
    - **Fix:** add `SessionOptions.MaxLifetime`. The sign-in time is sealed in the cookie and never moved by a slide.

11. **[WEAK] [med] An in-flight `Set` can bring back a revoked session.**
    - **What happens:** security.md:88 states it as open and expects the User Provider to refuse it. The template's User Provider (`auth.go.tmpl:173-190`) does not.
    - **Fix:** `Set` from a loaded session saves the new id only if the old id still exists: delete the old if present, then insert, atomically in the store. A missing row means revoked, so nothing is saved. Hold it with `bitetest.TestOwnerSessionStore`.

12. **[WEAK] [med] Personal answers carry no cache directive.**
    - **What happens:** outside streams and files, the core sets no `Cache-Control`. `CSRF` adds a `Set-Cookie` to every safe answer that lacks the token (`csrf.go:150-154`), including cacheable GETs and GETs from non-browser clients.
    - **Elsewhere:** Spring Security sends no-cache headers by default, and Django adds `Vary: Cookie`.
    - **Fix:** an answer carrying a session or CSRF `Set-Cookie`, or served on a route whose policy reads a credential, gets `Cache-Control: private, no-store` unless the handler set one.

13. **[WEAK] [med] An unlisted load balancer goes unnoticed.**
    - **What happens:** `ClientAddr` is the peer whenever the peer is not trusted (`proxies.go:163-171`), with no warning when it sends `X-Forwarded-For`. The template's 600-a-minute `address` limit becomes one bucket for the whole site, and every log line shows the balancer's address.
    - **Fix:** log once at Warn, naming the peer and the header, and have `bites check` report it.

14. **[WEAK] [med] A rate-limit store outage takes the whole app down.**
    - **What happens:** a store error is a 500 (`limit/rate.go:57-60`). The limiter is app-wide (`app.Use`), so a Redis outage answers every request 500. Failing open means writing a wrapper `Store`, which an agent will not do.
    - **Fix:** when `Store` is set, require `RateOptions.OnStoreError` (`Refuse` or `Allow`), logged at Warn either way.

15. **[WEAK] [med] The password hasher's queue is unbounded.**
    - **The queue:** `Hasher.acquire` waits only on the context (`modules/password/password.go:137-150`), and a request has no deadline by default, so a flood of sign-ins piles up connections.
    - **The bound:** it is per `Hasher`, not per process as security.md:94 says. Two `Accounts` without a shared `Hasher` allow 8 hashes, about 512 MiB.
    - **Fix:** a bounded backlog and a 503 with `Retry-After`, as `limit.Concurrency` does, and correct the page.

16. **[WEAK] [med] Slow readers can get honest sockets closed.**
    - **The budget:** when `SendBudget` would be exceeded, the socket being sent to is closed, not the one hogging the budget (ADR 0037:9, :11). About 64 sockets that never read, at 1 MiB each, fill the 64 MiB default, and honest sockets that queue then close with 1013.
    - **The cap:** none per client. `MaxConns` is global (`app.go:50`), and `limit.Concurrency` stops counting once the handler returns (`limit/concurrency.go:105-106`).
    - **Fix:** close the largest queue first, and add a cap on sockets per client address.

17. **[WEAK] [med] `Options.WebSocketOrigins` also governs CSRF.**
    - **Evidence:** ADR 0057:22 admits the name "reads as sockets only". It rejected a second option, but not a rename.
    - **Fix:** rename it before the tag to `Options.Origins` (and `AnyOrigin`): still one spelling, and the name an agent will look for.

18. **[WEAK] [med] The WebSocket Origin check ignores the scheme.**
    - **What happens:** `sameAuthority` accepts `http://host` (`websocket.go:505-515`). The stated reason is that the engine sees plain HTTP behind a proxy, which `Request.Scheme` from a trusted proxy solves (ADR 0025).
    - **Fix:** compare the scheme whenever it is known, from TLS here or a trusted `X-Forwarded-Proto`.

19. **[DEEPEN] [med] Object-level authorization cannot be typed.**
    - **What happens:** policies and Providers both refuse `path` fields (ADR 0102:13, ADR 0023:31), so "only the owner may see this post" is always written in the handler. That is OWASP API #1, and the check agents most often forget.
    - **Why the ADR does not settle it:** ADR 0102 rejected the policy route because the post would be loaded twice. A Provider allowed to read `path` would load it once, check the owner and hand the handler an `OwnedPost`, putting the check in the types.
    - **Fix:** allow `path` fields in Provider bundles.

20. **[WEAK] [low] A per-user limit has the wrong spelling.**
    - **What the docs say:** security.md:39 says to call `Allow` inside the User Provider. That charges every route that asks for `User` and leaves the 429 out of the API document (security.md:86).
    - **What already works:** `bites.Allow(func(ctx, u User) error { return perUser.Allow(ctx, u.ID) })` works per Router.
    - **Fix:** document that, or add a `limit.Rate` policy helper that declares its 429.

21. **[WEAK] [low] Topics have no subscription bound.**
    - **What happens:** nothing limits keys per socket or keys in total (`realtime/topics.go:143-245`). Keys made from client data (ADR 0084) let one socket subscribe without end.
    - **Fix:** add `MaxKeysPerSocket` and `MaxKeys`, refused with a close status.

22. **[WEAK] [low] Session sealing uses the raw key with a random nonce.**
    - **What happens:** cookies are sealed with AES-GCM under the raw key and a random 96-bit nonce (`session.go:798-799`) on every `Set` and every slide. The NIST limit is 2^32 seals per key, about 50 days at 1,000 a second. `Signer` and `Sealer` derive their keys; `Sessions` does not.
    - **Fix:** derive a key per cookie (HKDF with a random salt), or document how often to rotate.

23. **[WEAK] [low] Some docs no longer match the code.**
    - **`Timeout` on a Stream:** ADR 0032:35 says it cannot be caught because "a middleware is an opaque function". `Timeout` is now a route option (`timeout.go:17`) whose output type is known at Registration, so refuse it on a route returning `Stream` or `Events`.
    - **CORS and RequestID:** ADR 0032 lists "CORS before RequestID" as uncatchable, but `RequestID` is now `First` and that order is refused.
    - **"Page Router":** security.md:18 speaks of one, though HTML pages are a not-goal.
    - **Cookie on a 101:** ADR 0056:107 says a 101 "cannot carry the cookie". RFC 6455 §4.1 has the client process `Set-Cookie` on the handshake answer. Verify in a browser before relying on the rule.

24. **[WEAK] [low] The generated sign-up reveals which emails exist.**
    - **What happens:** the template's sign-up answers 409 for a taken address (`auth.go.tmpl:229-231`), while sign-in and reset deliberately hide it.
    - **Fix:** generate the "202, then check your mail" shape by default, or state why it was declined.

25. **[DEEPEN] [high] OAuth 2 and OIDC sign-in.**
    - **The gap:** ADR 0104:63 leaves OAuth to the application, and the roadmap has no entry. An application that writes it from scratch risks `state`, `nonce` and PKCE mistakes. Rails (OmniAuth), Laravel (Socialite), Django (allauth) and ASP.NET Core ship it; that claim is from knowledge, not checked.
    - **What exists:** `jwt` with JWKS, `Sealer` for the state cookie, `httpclient`.
    - **Fix:** a `modules/oidc` with discovery, PKCE, code exchange and ID-token verification, returning claims for `Session.Set`.

26. **[DEEPEN] [med] Second factor and re-authentication.**
    - **The gap:** `Attempt` returns the account and the session opens, with no "password done, second factor pending" state. Sensitive routes have no recent-auth policy.
    - **Fix:**
      - TOTP with recovery codes (stdlib HMAC).
      - A pending-session state in `auth`.
      - A `Recent(d)` policy reading a sealed `AuthAt`.
      - Later, WebAuthn as a module.

27. **[DEEPEN] [med] The account flows stop at reset.**
    - **The gap:** there is no change of password (checking the current one, then `RevokeOthers`) and no change of email (ADR 0104:21 only describes it). Every app has both, and both commonly leave tokens and sessions alive.
    - **Fix:** generate them.

28. **[DEEPEN] [med] Security events.**
    - **The gap:** successful and failed sign-ins, 429s, revocations, and CSRF or origin refusals reach only the access log, as a status.
    - **Fix:** typed hooks feeding audit logs (ASVS V7): `auth.Options.OnAttempt`, `Sessions.OnRevoke`, and an Observer event for CSRF refusals and policy denials.

29. **[DEEPEN] [med] Realtime presence and resume.**
    - **The gap:** delivery is at most once, with a `GapNotice`. SSE ids are sent (`stream.go:110`), but `Topics` replays nothing on `Last-Event-ID`, and there is no presence. Compare Phoenix Presence, Socket.IO connection-state recovery and Centrifugo history (from knowledge).
    - **Fix:** an optional bounded history per key (memory, Postgres, or a Redis stream) with resume by offset or `Last-Event-ID`, and presence tracking across brokers in the manner of `SocketOwners`.

30. **[DEEPEN] [low] Browser token auth on sockets.**
    - **The gap:** a browser cannot set `Authorization` on a WebSocket, so the token goes in the query, where proxies log it. The access log already strips the query.
    - **Fix:** a short-lived, single-use ticket from `Sealer` with a documented pattern, or a token carried in `Sec-WebSocket-Protocol` once subprotocols land (roadmap 13).

31. **[DEEPEN] [low] Webhook body signatures as a policy.**
    - **The gap:** checking a Stripe or GitHub HMAC is handler code over `Raw.Bytes` (guide/requests.md:489), easy to forget, and a policy cannot read the body.
    - **Fix:** a `SignedBody(header, scheme, keys...)` route option, checked before decoding as `SignedURL` is, and stated in the API document.
