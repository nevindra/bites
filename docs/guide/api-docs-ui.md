# The API documentation UI

**Serve Swagger UI or Scalar for your OpenAPI document with the `docsui` package: a small page from your app, the interface loaded from a CDN at a pinned version.**

**Reference:** [`docsui`](../reference/docsui.md) · **Design:** [OpenAPI](../design/openapi.md)

```sh
go get github.com/nevindra/bites/docsui
```

`docsui` is a package of the core module, so an app that does not import it does not link it. See [Getting started](./getting-started.md) for fetching bites before the first release.

[The OpenAPI document](./openapi.md) says what the API is. This page is the browsable version of it.

## Mounting it

Serve the document, then point the page at it:

<!-- compiles: body -->
```go
app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1"})
docsui.Mount(app.Public(), "/docs", docsui.Config{SpecURL: "/openapi.json", Title: "Users API"})
```

- `GET /docs` answers an HTML page.
- Swagger UI's start script is at `/docs/init.js`. The page links it relative to itself.
- Both are fixed bytes built when `Mount` runs, so a request costs what a [`Bytes`](./responses.md) answer costs.
- Choose Scalar with `UI: docsui.Scalar`.

## Behind a prefix

A proxy may serve the app under `/v1` and strip it. Give `SpecURL` relative to the page, so the browser keeps the prefix:

<!-- compiles: body -->
```go
docsui.Mount(app.Public(), "/docs", docsui.Config{SpecURL: "openapi.json"})
```

## The version and the CDN

The browser loads the interface from `https://cdn.jsdelivr.net/npm` at an exact version, so the page you tested is the page it gets. The defaults are `docsui.SwaggerVersion` and `docsui.ScalarVersion`. They were not fetched when the module was written, so confirm one on the CDN or set your own:

<!-- compiles: body -->
```go
docsui.Mount(app.Public(), "/docs", docsui.Config{
	SpecURL:         "/openapi.json",
	Version:         "5.34.1",
	ScriptIntegrity: "sha384-...", // from the CDN, once
})
```

To use no third party at all, mirror the package to a host you control (`CDN: "https://assets.example.com/npm"`) or serve the assets from your own app at a same-origin path (`CDN: "/docs/assets"`). A same-origin path keeps `'self'` as the only script origin in the `Content-Security-Policy`.

## Content-Security-Policy

The page has no inline script. Its `Content-Security-Policy`:

- names only `'self'` and the CDN's origin for scripts
- forbids frames and bases
- allows connections to your own origin, and to the origin of `SpecURL` if it has one
- allows `'unsafe-inline'` for styles, because both interfaces draw with inline styles

If your site sets its own policy in a middleware, give it the same origins or let this one stand.

## Keeping it private

Like every route, the page states who may read it. `app.Public()` above serves it to anyone. To keep the page and its script behind a login, mount on a Router with a policy:

<!-- compiles-with: var staffOnly func(context.Context, bites.Request) error; var cfg docsui.Config -->
<!-- compiles: body -->
```go
docsui.Mount(app.Require(bites.Allow(staffOnly)), "/docs", cfg)
```

The document is a separate route and states its own policy. Give it the same policy if the API's shape is not public. See [Policies](./policies.md).

The page and the script are not in the API document. `Mount` gives both routes [`bites.Undocumented()`](../reference/openapi.md#undocumented), since they are not operations of the API they show.
