# Routing

**How a route is matched, grouped and ordered: ServeMux's pattern syntax with stricter matching, routes on Routers that carry their policies, one fixed order of steps and a slow path for plain handlers.**

**Guide:** [routing](../guide/routing.md) · **Reference:** [app](../reference/app.md)

## Overview

Route patterns are written as `http.ServeMux` writes them (`/users/{id}`, `/files/{path...}`, `/{$}`), but matching is the framework's own, on method and path together, because the engine does not build an `*http.Request`. Routes are added to a Router, which comes only from `app.Public()` or `app.Require(policy)`, and grouped by prefix with `r.Group`; a request goes through a fixed order of steps.

```text
request
  1. app middleware            sees every request: 404, 405, a CORS preflight
  2. route matching            404, 405 + Allow   (problem+json)
  3. Router and route middleware, outermost Router first
  4. Providers the Input needs, and the policies after the Providers they need (ADR 0102)
  5. Input decoding, then Validate
  6. the handler

app.Public()                     a Router whose routes anyone may call
app.Require(p, more...)          a Router whose routes run the policies; there is no app.Get
r.Group("/admin")                a prefix; keeps r's policies, middleware and Providers
r.Use, r.Provide, r.Require      added to the Router's own; a Provider replaces the app's there
app.Check()                      compiles every route; the order of the calls never matters
```

A typed route always has a method. A plain `http.Handler` is mounted by `stdhttp.Handle(router, pattern, h)` as one typed route a method, as a slow path outside the allocation budget.

## Rules

1. **Patterns follow `http.ServeMux`, and two that conflict are refused by `Check`, each naming both and where each was registered.** The refusal is one of the `RegistrationErrors` `Check` returns, not a panic at the route call, so a route call needs no `recover`. A path that exists for other methods answers 405 with `Allow`, a GET route also answers HEAD, and matching allocates nothing once the app has started. ServeMux itself was not used because it needs an `*http.Request`. [ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)

2. **Matching is on raw segments, there are no automatic redirects and no host patterns.** A pattern is written as a client sends it, so a segment or a method no client can send (`:id`, `*`, `?`, a space, a non-ASCII byte, a bad `%`, `get`) is refused with the spelling to write. `/files/a%2Fb` matches `/files/{name}` with `a/b`; `/users` and `/users/` are two paths; a path containing `//`, `/./` or `/../` is a 400, so a load balancer that normalises differently cannot bypass routing. Code that turns a parameter into a file path goes through `os.Root`. [ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)
3. **A pattern ending in `/` is a rest wildcard in ServeMux, so a typed route refuses it, and the root alone is `/{$}`.** `Get`, `Post` and the other verbs refuse a pattern that ends in `/` and offer `/{$}`, `{rest...}` or, under a group, `""` for the group's own path; `Router.Handle`, which `stdhttp.Handle` uses, keeps the trailing slash for a mounted subtree. `{name...}` matches an empty remainder, `{name}` never matches an empty segment, one app uses at most 64 distinct methods, and the router also has method-less patterns: a method pattern beats a method-less one only when it is at least as specific on the path too (`GET /users/{id}` beats `/users/{id}`), and when one is more specific on the path and the other on the method, as `GET /` beside `/debug/` (a pprof mount) are, they conflict and `Check` refuses the second; `stdhttp.Handle` registers one route a method instead (a pattern with no method mounts every method it lists, `"GET /metrics"` one), so the root of an app that mounts something needs no special spelling. [ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)

4. **Routes are added to a Router, and a Router is grouped by prefix.** The App has no route method; a Router comes from `app.Public()` or `app.Require(p, more...)`, so a route without a decision about who may call it does not compile ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). `r.Group(prefix)` may hold wildcards (rule 9) and takes no option: a Router is given middleware, Providers and policies by its methods, and the options that describe a route (`MaxBody`, `Tag` and the rest) are given to each route, shared through a `[]RouteOption`. Routers nest, and versioned APIs that differ in naming are separate apps. [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)
5. **The order a request goes through is fixed:** app middleware, route matching, Router and route middleware, Providers and policies (a policy after the Providers it needs, before the Input's other Providers, [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)), decoding and `Validate`, the handler. This is why CORS is app middleware, and why a Provider's value reaches the access log through log attributes rather than middleware. [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)

6. **The order of the calls never matters, because Registration is `App.Check`.** A route method, `Use`, `UseEach` and `Provide` (on the app or a Router) only record the call and its line; `Check`, which `ListenAndServe`, `Serve` and `bitetest.New` call, compiles every route with every option of its scopes as they stand, so a `Use` reaches the routes added before it as well as after, and every mistake of the app is returned at once as `RegistrationErrors`, each with its line. Within a scope, middleware runs in the order of its `Use` calls. A mistake that depends only on the call itself (a nil handler, a pattern that is not one) still panics at the call, and anything added after `Check` panics. [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)
7. **A plain `http.Handler` is served by `stdhttp.Handle` as a slow path outside the allocation budget, from a package of its own.** Each such request builds an `*http.Request` and a `ResponseWriter` and runs the handler on a goroutine, so it can stream and flush. The handler gets the body the client sent on every method, GET, HEAD and DELETE included, and its routes are marked `RouteInfo.Mounted`; a mounted GET allocates 32 times against the typed request's 2. There is no other way round: the App owns the listener, so a `net/http` application moving over is mounted inside it at `"/"` and replaced a group of routes at a time. The core never imports `net/http` (a test checks it), and `stdhttp` is the only package that does. [ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)

8. **A route method returns a typed `Route`, and its URL is built from the route's own Input type.** `route.URL(in)` takes an Input value, reads its fields tagged `path` and `query` and returns the pattern with the Routers' prefixes, each wildcard escaped as one segment, and the query as the route reads it (a field with a `default` tag is left out when it holds the default or its zero); a route that does not exist, a field that is not there or a value of the wrong type does not compile, and a route has no string name. The URL is a path, because the public origin is per request (`Request.PublicURL` adds it); a mistake that depends on a value (an empty segment, a `SignedURL` route's plain URL, a route of an app not yet checked) panics with a `*LinkError` naming the field; `Signer.SignURL(route, in, expires)` signs a route's URL for the route's own method, and `seal.SignedURL(signer)` is the policy that checks it. [ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)

9. **A group prefix may hold a wildcard, and a Router's Provider reads it, so a policy decides about the object in the path.** `org := app.Require(signedIn).Group("/orgs/{org}")` gives every route under it the parameter `org`; `org.Provide` of a Provider whose bundle has `Name string \`path:"org"\`` makes an `Org` once a request, and `org.Require(bites.Allow(isMember))` decides from `Org` and `User` for every route under it, so a handler that forgets the check cannot be written. An Input may declare the wildcard too, or leave it. The document lists it on every route. Refused: a `path` tag the Router's prefix does not hold, a repeated name in a prefix or a route, and `{rest...}` or `{$}` in a prefix. A policy never reads `path` itself. [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0018](../adr/0018-the-router-follows-servemux-rules.md) | ServeMux's pattern syntax, matched by our own stricter router |
| [0019](../adr/0019-plain-http-handlers-are-a-slow-path.md) | a plain `http.Handler` is a slow path in its own package, and the app is never served as one |
| [0007](../adr/0007-mistakes-are-refused-at-registration.md) | Registration is `App.Check`, which returns every mistake of the app at once |
| [0048](../adr/0048-groups-and-the-order-things-run-in.md) | Routers grouped by prefix, the fixed order of steps, and an order of calls that never matters |
| [0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md) | a route is added to a Router from `app.Public()` or `app.Require(policy)`, so a route with no policy does not compile |
| [0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md) | a route method returns a `Route[In]`; `Route.URL(in)` writes its URL from the Input value, `Signer.SignURL` signs it, `*LinkError` says what is wrong |

## Open questions

- **A mounted route is left out of the API document** (`stdhttp.Handle` routes are `Undocumented`, so a `Summary` or `Description` on one is refused); and `Hijack`, trailers, 1xx responses and per-request deadlines are not supported over the engine ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md), [reference](../reference/stdhttp.md)).
- **A mistake that depends on another call is found at `Check`, not at the line under the cursor.** A program that never calls `Check` (no test, no serve) never learns it; the skeleton's test calls it ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)).
- **A zero value that is valid is not caught.** `Route.URL` with an `int64` `path` field left unset builds `/users/0`, and a URL is not checked against `Validate`; `WebSocket` and `Static` return no Route ([ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)).
- **Host patterns** are absent from the first versions ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)).
- **Net/http's size.** Importing it adds a few megabytes to a stripped binary, which only an app that makes no HTTP calls saves ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)).
