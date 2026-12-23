# Security

**The security middleware and values: `SecurityHeaders`, the credentials and `ErrNoCredential`, `Session` and its `Sessions`, `CSRF`, signed URLs with `Signer`, sealed values with `Sealer`, and the `Secret` and `Key` types that hold what must not be printed.**

**Guide:** [security](../guide/security.md) · **Design:** [security](../design/security.md)

Each is a constructor in the root package that refuses a configuration that cannot work with a `RegistrationError` naming the constructor, the field and the line it was called from ([ADR 0032](../adr/0032-four-first-party-middleware.md)). The client's address and scheme they rely on are [`Request.ClientAddr`](./middleware.md#requestclientaddr) and [`Request.Scheme`](./middleware.md#requestscheme), behind the proxies of [`Options.TrustedProxies`](./app.md#trustedproxies). A refused request is a problem+json answer like any other, carrying the request id ([errors](./errors.md)).

The order, outermost first: `RequestID`, `CORS`, `SecurityHeaders`, a [`limit.Rate`](./limit.md#limitrate) by address, `CSRF`; then the Providers and policies, which run after every middleware, and where a limit per user is called.

<!-- compiles: body -->
```go
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute})
app.Use(middleware.RequestID(), middleware.SecurityHeaders(), perIP,
	middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}))
```

## Security headers

### `middleware.SecurityHeaders`

```go
func SecurityHeaders(opts ...SecurityHeadersOptions) Middleware
```

SecurityHeaders adds to every answer, errors included: `Content-Security-Policy` (`DefaultCSP` unless `CSP` is given), `X-Frame-Options` as the CSP's `frame-ancestors` says (`'none'` or an empty list gives `DENY`, `'self'` gives `SAMEORIGIN`, in any letter case, and a list of origins gives none), `X-Content-Type-Options: nosniff`, `Referrer-Policy` (`no-referrer` by default), `Permissions-Policy` (`DefaultPermissionsPolicy` by default), `Cross-Origin-Resource-Policy` (`same-site` by default), `Cross-Origin-Opener-Policy` and `Cross-Origin-Embedder-Policy` (only when given) and, when `Request.Scheme` is `https`, `Strict-Transport-Security` (`max-age=31536000`). It allocates nothing.

A header the answer carries already is kept and not added again: one the handler wrote (a `Bytes`' `Header`) or one a nearer `SecurityHeaders` added. A route that sends its own CSP keeps it and, since the CSP then owns the framing, gets no `X-Frame-Options` from this middleware. Two `SecurityHeaders` in one chain send each header once, the nearer one's value, so a page group's own `SecurityHeaders` under the app's replaces its policy.

It panics when more than one options value is given; the CSP has no `frame-ancestors` (`SecurityHeaders: CSP "default-src 'self'" has no frame-ancestors directive, so any site could frame these answers: ...`) or a byte a header cannot carry; the referrer policy is not one of the eight; the opener, embedder or resource policy is not one of its three values (`SecurityHeaders: CrossOriginOpenerPolicy "same-site" is not one of same-origin, same-origin-allow-popups, unsafe-none`); `PermissionsPolicy` is not a list of `name=value` members, leaves a quote or parenthesis open, or is given with `NoPermissionsPolicy`; `HSTSMaxAge` is negative or not whole seconds; `HSTSPreload` is asked without `HSTSIncludeSubdomains` and a year; or `NoHSTS` is given with an HSTS field.

Decision: [ADR 0053](../adr/0053-security-headers-are-one-middleware-with-safe-defaults.md).

### `middleware.SecurityHeadersOptions`

```go
type SecurityHeadersOptions struct {
	CSP                   string
	ReferrerPolicy        string
	HSTSMaxAge            time.Duration
	HSTSIncludeSubdomains bool
	HSTSPreload           bool
	NoHSTS                bool

	PermissionsPolicy         string
	NoPermissionsPolicy       bool
	CrossOriginOpenerPolicy   string
	CrossOriginEmbedderPolicy string
	CrossOriginResourcePolicy string
}
```

SecurityHeadersOptions configures `SecurityHeaders`; the zero value is the safe one. `CSP` must have a `frame-ancestors` directive. `ReferrerPolicy` is one of `no-referrer`, `no-referrer-when-downgrade`, `origin`, `origin-when-cross-origin`, `same-origin`, `strict-origin`, `strict-origin-when-cross-origin`, `unsafe-url`. `HSTSMaxAge` is 365 days when zero. `HSTSIncludeSubdomains` pins every subdomain to HTTPS too, so it is off by default. `NoHSTS` is for an app whose balancer already sends HSTS. `PermissionsPolicy` is a Structured Fields dictionary of `feature=allowlist` members and is `DefaultPermissionsPolicy` when empty; its shape is checked and its feature names are not, since a browser skips the names it does not know; `NoPermissionsPolicy` leaves it out, for a page group that needs the camera, the microphone or the location. `CrossOriginOpenerPolicy` is `same-origin`, `same-origin-allow-popups` or `unsafe-none` and is not sent when empty: `same-origin` breaks an OAuth or payment popup, `same-origin-allow-popups` keeps it. `CrossOriginEmbedderPolicy` is `require-corp`, `credentialless` or `unsafe-none` and is not sent when empty: `require-corp` blocks every cross-origin image, script or frame that does not send `Cross-Origin-Resource-Policy: cross-origin`. `CrossOriginResourcePolicy` is `same-site` when empty, `same-origin` or `cross-origin`: it decides who may load an answer as an image, script or frame, and a `fetch` under CORS is decided by CORS alone; `cross-origin` is for answers other sites embed.

### `middleware.DefaultCSP`

```go
const DefaultCSP = "default-src 'none'; frame-ancestors 'none'"
```

DefaultCSP is the policy `SecurityHeaders` sends when it is given none: nothing may load and no page may frame the answer, which is right for a JSON API.

### `middleware.DefaultPermissionsPolicy`

```go
const DefaultPermissionsPolicy = "geolocation=(), camera=(), microphone=()"
```

DefaultPermissionsPolicy is the `Permissions-Policy` `SecurityHeaders` sends when it is given none: the geolocation, camera and microphone off for the document and every frame in it, the value the OWASP Secure Headers Project recommends.

## Authentication

A credential is a type a Provider or a policy asks for: [`BearerCredential`](./providers.md#bearercredential), [`BasicCredential`](./providers.md#basiccredential) or [`APIKeyCredential`](./providers.md#apikeycredential). The framework reads it, answers a missing or malformed one, writes the challenge and states the scheme in the API document; the application's Provider verifies it ([ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md)). A shared secret is a policy: [`APIKey`](./policies.md#apikey), [`BearerToken`](./policies.md#bearertoken); several ways in are [`AnyOf`](./policies.md#anyof). The realm of every challenge is [`Options.AuthRealm`](./app.md#options), or the title of the API document, or `api`.

### `ErrNoCredential`

```go
var ErrNoCredential error
```

ErrNoCredential is wrapped by the error of a Provider or a policy whose request carries no credential of the kind it reads: the 401 of a `BearerCredential`, a `BasicCredential` or an `APIKeyCredential` that is absent, of `APIKey`, `BearerToken` and `SignedURL`, and of the Provider of `T` that `NewSessions` registers when the session holds no `T`. Find it with `errors.Is`. Each of those 401s carries `"code":"unauthorized"`, as does a 401 a credential's Provider returns with no code of its own; a code the Provider gave is kept. It is what makes "absent" different from "bad": a field `Opt[T]` of an Input or a bundle is absent when the Provider of `T` answers an error that wraps it, and [`AnyOf`](./policies.md#anyof) passes to its next policy on it; any other error, a credential that is present and not good among them, is the answer at once. A Provider of the application's that finds no credential says so with `fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))`, which answers 401 as `Unauthorized` does and is found as absent by whoever asks for the value. A 401 a credential's Provider returns that wraps it gets the challenge of an absent credential, with no `error="invalid_token"`, and still wraps it.

<!-- compiles: decls -->

```go
type User struct{ ID int64 }

func userOfCookie(ctx context.Context, req bites.Request) (User, error) {
	if _, ok := req.Cookie("sid"); !ok {
		return User{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	}
	return User{ID: 1}, nil
}
```

Guide: [authentication](../guide/security.md#authentication). Decision: [ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md).

## Rate limiting

The rate limiter is [`limit.Rate`](./limit.md#limitrate), in the core's package [`limit`](./limit.md), with its [`limit.Store`](./limit.md#limitstore) for a limit shared by several instances.

## Sessions

### `session.NewSessions`

```go
func NewSessions[T any](app *App, o SessionOptions) *Sessions[T]
```

NewSessions makes the sessions of type `T` for `app` and registers two Providers on it: one of `Session[T]`, which a handler asks for to `Get`, `Set` or `Clear` the session, and one of `T`, which a handler or another Provider asks for when it needs the signed-in value. An app may call `NewSessions` more than once when each call uses a distinct session type `T` and a distinct resolved cookie name (`SessionOptions.Cookie`), for example a user session and an operator session with separate keys, stores and TTLs. A request whose session holds no `T` is a 401 that wraps `ErrNoCredential`, so `Opt[T]` and `AnyOf` treat it as absent. The API document states the session cookie, by the name in `SessionOptions.Cookie`, as the credential of every route that asks for `T`, directly or through another Provider or a policy, with the 401; a route that asks for `Session[T]` alone, a sign-in, is documented as needing none. The returned `Sessions` is for [`RevokeOwner`](#sessionsessionsrevokeowner) and `bitetest.ActingAs`.

Each mistake panics at the call, naming where it was called, with the label `NewSessions[T]:` (the type is written as the application names it). The two rows that name `Check` are returned by it instead:

| Mistake | Message |
|---|---|
| `app` is nil | `the app is nil: give the *App the sessions are for, as session.NewSessions[Cart](app, session.SessionOptions{...})` |
| called after `Check` | `called after Check, which has compiled every route already, so the routes that ask for Session[Cart] would not have it: call NewSessions before Check, ListenAndServe, Serve or bitetest.New` |
| a `Store` with a lifetime (a table, a `Run`, a `Check`, a `Close`) that was never given to `Manage` (refused by `Check`, a deployment's start and `bites check`, not by `bitetest.New`) | `app: NewSessions[Cart]: Store: redissession/bites:sess was never given to app.Manage: its Check is not made at start, and a wrong address or a missing table shows at the first request. Give it to Manage as app.Manage(store)` |
| `Sockets`, or the Broker of a `realtime.SocketOwners` given as `Sockets`, that was never given to `Manage` (refused as the row above) | `app: NewSessions[Login]: Sockets: Broker: pgnotify was never given to app.Manage: it never runs, and nothing published by another instance arrives; /readyz does not ask its Ready; it is not closed at shutdown. Give it to Manage as app.Manage(broker)` |
| the app already has a Provider of `Session[T]` | `the app already has a Provider of Session[Cart] (at main.go:21); NewSessions provides Session[Cart] itself, so remove that Provide` |
| the app already has sessions of `T` | `the app already has sessions of Cart, registered at main.go:21: use a distinct session type and SessionOptions.Cookie for each NewSessions` |
| the app already has a Provider of `T` | `the app already has a Provider of Cart (at main.go:21); NewSessions provides both Session[Cart] and Cart, so remove that Provide or use a distinct session type` |
| the resolved cookie name is already used by another `NewSessions` | `Cookie "__Host-session" is already used by NewSessions[Cart] (at main.go:21), so the two sessions would overwrite each other's cookie: set a distinct SessionOptions.Cookie on each NewSessions` |
| `Path` or `Domain` holds `;`, CR or LF | `Path or Domain has a character a cookie attribute cannot carry` |
| `MaxLifetime` is negative or not whole seconds | `MaxLifetime is -1s, which is not a whole number of seconds: give zero for the default, or whole seconds` |
| `MaxLifetime` without `RefreshAfter` | `MaxLifetime is set but RefreshAfter is not, and a session that does not slide already ends MaxAge (24h0m0s) after its Set: give RefreshAfter, or drop MaxLifetime` |
| `MaxLifetime` under `MaxAge` | `MaxLifetime is 1h0m0s, under MaxAge (2h0m0s), so the absolute end would come before the sliding one: give at least MaxAge, or zero for the default` |
| `Sockets` with a `T` that states no owner | `SessionOptions.Sockets is set but Cart states no owner (a SessionOwner method), so RevokeOwner, the only call that closes them, cannot be used: add func (Cart) SessionOwner() string and give a Store, or drop Sockets` |
| `T` is not a type of your own (`string`, an unnamed struct) | `the session's type string is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }` |
| `T` is an interface | `the session's type Cartish is an interface, which cannot be decoded from a cookie: give a struct of plain fields` |
| `Keys` is empty | `Keys is empty: give at least one Key of 32 random bytes (crypto/rand), kept outside the source` |
| a `Key` is all zeros | `Keys[0] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand, or read one from your settings with bites.ParseKey` |
| a `Key` is given twice | `Keys[1] is the same key as Keys[0]` |
| `Cookie` is not an HTTP token | `Cookie "my session" is not a cookie name: use an HTTP token` |
| the `__Host-` prefix with a `Domain`, a `Path` other than `/` or `NotSecure` | `Cookie "__Host-s" has the __Host- prefix, which browsers accept only with Secure, Path=/ and no Domain: drop the prefix or those options` |
| the `__Secure-` prefix with `NotSecure` | `Cookie "__Secure-s" has the __Secure- prefix, which browsers accept only with Secure: drop the prefix or NotSecure` |
| `SameSite` is `NoSameSite` with `NotSecure` | `SameSite is None without Secure, which browsers reject: drop NotSecure` |
| a route that is not GET, HEAD, OPTIONS or TRACE reads the session, its `SameSite` is `NoSameSite` and no `CSRF` is on the app or the route (refused at `Check`, naming the route) | `the route reads a session whose cookie is SameSite=None, which a browser sends on a request another site makes, and no CSRF middleware is on the app or the route: give app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: ...})) with the origins of your front end, or use the zero SameSite (Lax), which that request does not carry` |
| `MaxAge` is negative or not whole seconds | `MaxAge is -1s, which is not a whole number of seconds: give zero for 24 hours, or whole seconds` |
| `RefreshAfter` is negative or not under `MaxAge` | `RefreshAfter is 1h0m0s, but it must be under MaxAge (1h0m0s) and not negative, or a session would expire before it is refreshed: give MaxAge/2, or zero for a session that does not slide` |
| `T` has a part that JSON does not read back (below) | `the session's type does not read back what it writes: Login.role is unexported, so it is not written and reads back empty: export it, or tag it json:"-" to leave it out on purpose` |
| `T` has `json:",omitempty"` on a pointer, an `Opt` or a `Null` | `the session's type does not read back what it writes: Login.Org is tagged ,omitempty on a *string, so a value written as "", [], {} or null is not written and reads back as nil: write json:",omitzero", which leaves out only a nil` |
| `T` cannot be encoded as JSON for another reason | `the session's type Login cannot be encoded as JSON, so it cannot be kept in a cookie or a store: give a type of plain fields: ` and then the error of `encoding/json/v2` |

A session is JSON, so these parts of a type are refused, each naming the field: an unexported field without `json:"-"`, an interface (`any` included: use a concrete type or `json.RawMessage`), a `bites.Secret` or `bites.Key` (they write a mask), a `time.Duration`, a channel, a function, a complex number, a map whose keys are not strings or numbers, and `json:",omitempty"` on a pointer, an `Opt` or a `Null`, since it does not write a `""`. A type that decodes itself (`UnmarshalJSON`, `UnmarshalText`) is not looked into. A session that does not decode into `T`, as after a deploy that changed it, is no session, logged at Warn at most once a minute.

The rows for a `T` that states an owner are under [`SessionStore`](#sessionsessionstore). A second `Provide` of `T` or of `Session[T]` in the same scope is refused at `Check` as any second Provider of a type is.

Guide: [keeping a session](../guide/security.md#keeping-a-session). Decision: [ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md).

### `session.Sessions`

```go
type Sessions[T any] struct {
	// unexported fields
}
```

Sessions seals and opens the session cookie of type `T` with AES-256-GCM, or keeps the value in a `SessionStore` with a sealed id in the cookie. It is what `NewSessions` returns: a handler reaches the session through the Providers it registered, so a `Sessions` is kept for `RevokeOwner` and for [`bitetest.Client.ActingAs`](./bitetest.md#bitetestclientactingas).

### `session.Session`

```go
type Session[T any] struct {
	// unexported fields
}
```

Session is the request's session: the value `T` the application keeps for a browser, and the way to change it. An Input asks for it as an untagged field of the type `Session[T]`, which the Provider `NewSessions` registered fills with the session the cookie holds, or with an empty one for a request with no cookie, one that opens with no key, or one past its `MaxAge` (`IsNew` true, `Get` false), which is not an error. A store's error when it loads is logged and answers a 500 that names the sessions. `Get` reads it; `Set` and `Clear` change it, and the framework saves the change and sends the cookie after the handler returns, so the answer is still the return value and a handler has no cookie to forget. Nothing is saved when the answer is an error (a status of 400 or more). A `Session` is a handle on its request's session: do not keep it past the answer. A `Set` or `Clear` on it after the handler returned changes nothing and, when the answer succeeded, is logged at Warn. It is not safe for use from several goroutines at once. A `Session` made by hand (`var s session.Session[T]`) has nowhere to keep a change: `Get` answers false, `Set` and `Clear` panic naming what to change.

### `session.Session.Get`

```go
func (s Session[T]) Get() (T, bool)
```

Get returns the session's value and whether the session holds one: false for a new session and after `Clear`. A `Set` or `Clear` made earlier in the same request shows: `Get` answers what the session will hold when the answer is sent.

```go
cart, _ := in.Cart.Get() // the zero Cart for a new session
```

### `session.Session.Set`

```go
func (s Session[T]) Set(v T)
```

Set makes `v` the session's value, under a new session id, and saves it after the handler returns: the sealed cookie, or with a store the row and a cookie of the sealed id. The old id is deleted from the store once the answer carries the new cookie, so an id that someone planted or saw before cannot follow the session up (session fixation): a sign-in has one call to make, and it is the safe one. The session lives `MaxAge` from the save. Nothing is saved when the answer is an error; when a middleware turns the answer into one after the handler, the new row is deleted and the browser's old cookie keeps opening the session as it was, with a Warn (`the answer did not carry the session's new cookie ...`). A failure to delete the old id comes after the answer is decided, so it is logged at Error and the old id opens until it expires. When the cookie would be over 4096 bytes, or the store fails to save the new one, the answer is a 500 problem+json that names `NewSessions[T]` and says the cause is in the log, nothing is sent, and the log line holds the cause (keep less in the session, or give `SessionOptions` a `Store`). The handler has already run when that happens, so what it did to its own database stands. Calling `Set` twice keeps the last value; a `Clear` after a `Set` wins, and a `Set` after a `Clear` starts a fresh session again: with a store, a plain `Set` on a loaded session renews the existing row (`Store.Renew`) and answers 401 if that row ended while the request ran, whereas calling `Clear` before `Set` saves a brand-new session (`Store.Save`) regardless of whether the incoming cookie's row still exists (for sign-in or password reset after `RevokeOwner`) and deletes any remaining old id once the new cookie is sent. The new row is saved before the old one is deleted, so a store that fails between the two leaves the session as it was. When the answer is a stream, the cookie is in its head; when it is a WebSocket's 101, which cannot carry one, the change is not saved and is logged at Warn. A middleware that turns a successful answer into an error after the handler has returned does not unsave it: with a store the session has moved to a new id and the browser is not told.

```go
in.Session.Set(Login{UserID: acct.ID}) // the answer carries the cookie
```

### `session.Session.Clear`

```go
func (s Session[T]) Clear()
```

Clear ends the session after the handler returns: it deletes it from the store and sends the cookie that deletes it from the browser (`Max-Age=0`). Without a store, a copy of the cookie taken before still opens until it expires: a session that must be revocable needs a store. Nothing is cleared when the answer is an error (a status of 400 or more), so a handler that signs the user out and then fails leaves them signed in.

### `session.Session.IsNew`

```go
func (s Session[T]) IsNew() bool
```

IsNew reports whether the request came with no session: no cookie, one that did not open, or one that had expired. It answers for the request as it came, so it stays true after a `Set`; `Get` answers for the session as the handler has left it.

### `session.Session.StoreID`

```go
func (s Session[T]) StoreID() string
```

StoreID is the id the session has in its `Store`: the 22 characters the store was given by `Load`, `Save`, `Renew`, `Touch` and `Delete`. It is what an application keys a row on when something should live and die with a browser's session, such as a push subscription, a list of "your sessions" with this one marked, or a lock or a draft per session. It is empty for a session with no `Store` (the cookie holds the whole value), for a new session, and for a zero `Session`. It is the id the request came with: a `Set` gives the session a new id after the handler returns, which the handler does not learn, and the old id goes with it, so a row hung off the old id goes with it. The id is a secret of the same kind as the cookie that names it: do not log it or send it to the browser; key rows on a hash of it, as `pg/session` does.

### `session.Session.RevokeOthers`

```go
func (s Session[T]) RevokeOthers(ctx context.Context) (int, error)
```

RevokeOthers ends every other session of this session's owner (from `T.SessionOwner()`) now, and keeps this one, and returns how many it ended: "sign out everywhere else", and a password change. The browser keeps its cookie, so the handler returns none. It needs what [`RevokeOwner`](#sessionsessionsrevokeowner) needs, a `T` with `SessionOwner`, and returns an error, ending nothing, for: a new session that the handler has not `Set` (it is not in the store: `Set` it first); an empty owner; a session this request has `Clear`ed, which leaves nothing to keep (call `RevokeOthers` before `Clear`); a session that ended elsewhere since the request loaded it, found by loading its own id before deleting anything; and a call after the handler returned. Calling it before or after a `Set` keeps the id the request came with until the `Set` is saved, so a `RevokeOwner` in between still makes the `Set` a 401. The owner is that of the value `Get` answers at the call, so after a `Set` it is the one the `Set` names, and the session the `Set` makes is then the only one left. After a `Set` the count leaves out the session the request came with. A sign-in that signs out everywhere else is `Set` and `RevokeOthers`.

```go
n, err := in.Session.RevokeOthers(ctx) // n other sessions of this User ended
```

Decision: [ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md).

### `session.SessionOptions`

```go
type SessionOptions struct {
	Keys         []Key
	Cookie       string
	MaxAge       time.Duration
	Path, Domain string
	SameSite     SameSite
	NotSecure    bool
	Store        SessionStore
	RefreshAfter time.Duration
	MaxLifetime  time.Duration
	Sockets      SocketCloser
}
```

SessionOptions configures `NewSessions`. `Keys` are [`Key`s](#key), 32 random bytes each (read one from a setting with `ParseKey`); the first seals and every one opens. **Rotate a key in two deploys**, because an instance not yet updated refuses what an updated one seals: add the new key after the old one and deploy, then move it first and deploy, and drop the old one after `MaxAge`. A cookie no key opens is no session, logged at Debug with a count. `Cookie` is `__Host-session` when empty (`session` when `Domain`, another `Path` or `NotSecure` rule the prefix out); the API document states it by this name, so it is written here and nowhere else. `MaxAge` is 24 hours when zero, counted from the last `Set`, sealed in the cookie and checked on every request. The cookie is always `HttpOnly`, and `Secure` and `SameSite=Lax` unless loosened. `RefreshAfter` makes a session slide: a request whose session was last saved more than `RefreshAfter` ago gets its expiry moved by the framework, so a session in use lives `MaxAge` from its last use and one left alone still expires. The Provider of `Session[T]` does it: with a `Store` by [`SessionStore.Touch`](#sessionsessionstore), which changes the expiry and nothing else, under the same id; with none by sealing the value again. It adds the new cookie to the answer when its status is under 400 and the answer sets no cookie of the session's name itself, so a `Set` or `Clear` of the handler wins; a WebSocket's 101 is not refreshed. Zero is never. It must be under `MaxAge`, and `MaxAge/2` saves a session at most twice a `MaxAge`. A refresh that fails is logged at Warn (`bites: a session was not refreshed; it keeps the expiry of its last Set`) and the request goes on. A refresh never recreates a session that ended since the request loaded it: `Touch` finds no row, the slide is logged at Info (`bites: a session ended before it could be refreshed, so its cookie is not extended`) and the answer carries no new cookie, so a `RevokeOwner` ("sign out everywhere") holds against a request in flight. `MaxLifetime` is the absolute end of a sliding session: the time of the `Set` that made it is sealed in the cookie and a slide never moves it, so a session ends `MaxLifetime` after its `Set` however much it is used. It is read only with `RefreshAfter`; zero is **30 days**, or `MaxAge` when that is longer. It must be at least `MaxAge` and whole seconds, and is refused without `RefreshAfter`. A `Set` starts it again, so `Set` at sign-in and not on every request. A `Set` from a session loaded from a `Store` is kept only if the id it loaded still exists: when a `RevokeOwner`, a `Clear` or another `Set` ended it in flight, the new row is deleted and the answer is a 401 (`the session ended while this request ran`), so a revoked session does not come back; the Provider of the User still refuses a disabled User on every request. The AES key of a cookie is derived with HKDF-SHA256 from the `Key`, the cookie's name and the hour it is sealed in, so no key seals more than an hour of cookies; a cookie sealed by an earlier version does not open, and its user signs in again. An answer that carries a session cookie, or that was made for an open session, is sent `Cache-Control: private, no-store` unless the handler set a `Cache-Control`. `Sockets` is what [`Sessions.RevokeOwner`](#sessionsessionsrevokeowner) closes the owner's WebSockets with: give the [`realtime.SocketOwners`](./realtime.md#realtimesocketowners) the routes `Add` their sockets to. Nil closes none. It needs a `T` with `SessionOwner` and is refused without one.

### `session.SocketCloser`

```go
type SocketCloser interface {
	Close(owner string, status uint16, reason string) (int, error)
}
```

SocketCloser closes the open WebSockets of one owner on every instance of the app; a [`*realtime.SocketOwners`](./realtime.md#realtimesocketowners) is one. Give it as `SessionOptions.Sockets`, and `Sessions.RevokeOwner` closes the owner's sockets with [`CloseUnauthorized`](./websocket.md#closeunauthorized) (4401) after it ends the sessions. The owner is the string the routes gave `SocketOwners.Add`, the one `SessionOwner` returns.

### `session.SessionStore`

```go
type SessionStore interface {
	Load(ctx context.Context, id string) (data []byte, found bool, err error)
	Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error
	Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (kept bool, err error)
	Touch(ctx context.Context, id string, expires time.Time) (found bool, err error)
	Delete(ctx context.Context, id string) error
	DeleteOwner(ctx context.Context, owner, keep string) (int, error)
}
```

SessionStore keeps sessions on the server, for a value too large for a cookie or a session that must be revoked at once. An id is 22 characters of base64url over 16 random bytes; the data is the JSON of `T`. An owner is the User a session belongs to: what `T.SessionOwner()` returns, `""` for a type without one. The store keeps its own index from an owner to its ids, and is told no tenant or other column. Two `Sessions` types over one store share its owners.

| Method | Promise |
|---|---|
| `Load` | The data of `id`, or `found` false for a missing or expired one, which is not an error. |
| `Save` | Keeps data for `id` until `expires` under `owner`, replacing what `id` had, owner included. An empty owner is a session `DeleteOwner` never finds. |
| `Renew` | `Save` of `id`, only while `old` holds a session that has not expired. Otherwise it writes nothing and returns `false`. It leaves `old` as it was. |
| `Touch` | Moves the expiry of `id` and nothing else. It never creates a row: a missing or expired `id` is `found` false. |
| `Delete` | Forgets `id`. A missing id is not an error. |
| `DeleteOwner` | Forgets every session of `owner` but the one whose id is `keep`, and returns how many. An empty `keep` keeps none. An owner with none is `(0, nil)`. |

- Expiry is judged on `bites.Now(ctx)`, the clock that computed `expires`, never on the store's clock or a database's `now()`. A store with a TTL of its own (Redis) sets it to `expires` minus `bites.Now(ctx)`.
- `Renew` looks at `old` and writes `id` in one atomic step for every instance. A delete of `old` (`RevokeOwner`, a `Clear`, a `Set` elsewhere) is either seen by `Renew`, or comes after it and finds `id` under the owner too.
- A store that cannot do `Renew` in one step is not a `SessionStore`.

The calls after the handler returns:

| The handler | Store calls |
|---|---|
| `Set` on a session the request loaded | `Renew`, then `Delete` of the old id once the answer carries the cookie: **2** |
| `Set` on a new session | `Save`: **1** |
| no `Set` or `Clear`, on a session due for a refresh | `Touch`: **1** |

`pg/session`, `redis/session` and `sqlite/session` implement it. [`bitetest.TestSessionStore`](./bitetest.md#bitetesttestsessionstore) holds a store to it.

Refused by `NewSessions` (after the label `NewSessions[T]:`):

| Mistake | Message |
|---|---|
| `T` has `SessionOwner` and there is no `Store` | `Login states an owner (a SessionOwner method) but SessionOptions has no Store, and a session sealed in a cookie cannot be revoked: give a Store, or drop the SessionOwner method` |
| `SessionOwner` is declared on `*T` | `SessionOwner is declared on *Login but a Session holds a Login, so it would never be found: declare it on the value receiver, func (Login) SessionOwner() string` |
| `SessionOwner` is not `func() string` | `Login has a SessionOwner method of type func(x.Login) int; it must be func() string, returning the owner of the session` |

Decision: [ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md).

### `session.Sessions.RevokeOwner`

```go
func (s *Sessions[T]) RevokeOwner(ctx context.Context, owner string) (int, error)
```

RevokeOwner ends every session of `owner` at once, closes the owner's WebSockets, and no [event stream](../guide/streaming.md#ending-a-stream-at-sign-out), when `SessionOptions.Sockets` is set (with `CloseUnauthorized`; an error from that is returned with the count, saying the sockets may still be open), and returns how many sessions it ended: "sign out everywhere", and a User who has been disabled. `T` must have `func (T) SessionOwner() string`, and then `NewSessions` requires a `Store`; for a `T` without `SessionOwner` it returns an error saying what to add, and an empty owner is an error too, since it names no one. A browser that holds the cookie of an ended session is a new session on its next request. A request that loaded the session before the call gets a 401 when it `Set`s it after, but a sign-in running beside the call still makes a session, so the Provider of the User must refuse a disabled User on every request. After a password change that means comparing a counter of the account with the one the session was made with ([guide](../guide/security.md#ending-every-session-of-one-user)). With no `Sockets` set, close the User's sockets yourself with [`realtime.SocketOwners.Close`](./realtime.md#realtimesocketownersclose) after this.

```go
func (l Login) SessionOwner() string { return l.UserID }

n, err := logins.RevokeOwner(ctx, userID) // n sessions ended
```

## Cross-site request forgery

### `middleware.CSRF`

```go
func CSRF(o CSRFOptions) Middleware
```

CSRF lets a state-changing request through only when the browser says it came from a listed origin, or, from a client that says nothing, when it carries the token. `GET`, `HEAD`, `OPTIONS` and `TRACE` pass, and one without the token cookie gets it, unless the answer is a 101 or a 304, or its `Cache-Control` lets a cache keep it: `public`, `immutable`, or a `max-age` or `s-maxage` above 0, with neither `private` nor `no-store`. A cache would hand one token to every visitor. A request with an `Authorization: Bearer` header that carries a token passes, with cookies or without, since no browser adds one on its own (a script whose cookie jar kept the token cookie is not refused for it). A request with no `Cookie` header and no credentials a browser sends again by itself (`Basic`, `Digest`, `Negotiate`, `NTLM`) passes, except a form's body (`application/x-www-form-urlencoded`, `multipart/form-data` or `text/plain`), or a request with no `Content-Type`, with no `Authorization` header, which the browser says came from an origin not listed, is refused even with no cookie, because a page elsewhere could post the attacker's own credentials to a sign-in form and leave the browser signed in to the attacker's account (login CSRF). `Sec-Fetch-Site: same-origin` or `none` passes; `same-site` or `cross-site` passes only with a listed `Origin`. Without `Sec-Fetch-Site`, a listed `Origin` passes and any other (`null` included) is refused. With neither, the `X-CSRF-Token` header must equal the token cookie, compared in constant time. A refused request is a 403 problem+json. A request that passes allocates nothing.

It panics when an origin is `"*"` or not a full origin, the cookie or header name is not a token, or a `__Host-` or `__Secure-` cookie is asked for with `NotSecure`. With no origin of its own it reads the app's list, and is refused when it is given to an app with none, or to one with `Options.AnyOrigin` (below, and [ADR 0057](../adr/0057-csrf-trusts-the-browsers-origin-and-falls-back-to-a-double-submit-token.md)).

An operation behind it whose method is not `GET`, `HEAD`, `OPTIONS` or `TRACE` has a 403 in the API document ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).

Decision: [ADR 0057](../adr/0057-csrf-trusts-the-browsers-origin-and-falls-back-to-a-double-submit-token.md).

### `middleware.CSRFOptions`

```go
type CSRFOptions struct {
	Origins   []string
	Cookie    string
	Header    string
	NotSecure bool
}
```

CSRFOptions configures `CSRF`. `Origins` are full origins, the app's own included, matched whole, without regard to the case of ASCII letters, and compared with `Origin`, never with `Host`. The scheme's default port is refused, since a browser leaves it out, and a host with a trailing dot is another origin, listed apart. Empty means the app's list, the origins given to [`Options.Origins`](./websocket.md#optionsorigins), so an app with forms and sockets names its pages once; the middleware reads them when a request arrives, and is refused when it is given to the app (`App.Use`, or a group's or a route's `Use`), not in `CSRF`,  when the app has no list (`CSRF: Origins is empty and the app has no list to take them from: ...`) or its list is `Options.AnyOrigin`. A list given here is the middleware's own and is not compared with the app's. A safe answer that issues the token cookie is sent `Cache-Control: private, no-store` unless it has a `Cache-Control`, so a shared cache does not hand one browser's token to another. CORS's `Origins` do not default to the app's list, because they name a different trust. `Cookie` is `__Host-csrf` when empty (`csrf` with `NotSecure`); the cookie is not `HttpOnly`, because the page's script reads it and sends it back in `Header`, `X-CSRF-Token` when empty.

## Signed URLs

### `seal.NewSigner`

```go
func NewSigner(keys ...Key) *Signer
```

NewSigner makes the `Signer` that signs URLs and, given to [`SignedURL`](./policies.md#sealsignedurl), checks them. The first key signs and every key verifies. Rotate a key in two deploys, as [session keys](#sessionsessionoptions): add the new key after the old one and deploy, then move it first and deploy. Drop the old one once the last URL it signed has expired. Each key is a [`Key`](#key), 32 random bytes from `crypto/rand`, kept out of the source. It panics, naming the line, when no key is given, a key is all zeros or two keys are equal.

Decision: [ADR 0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md).

### `seal.Signer`

```go
type Signer struct{ /* unexported */ }
```

Signer makes signed URLs with `SignURL` and is the check `SignedURL` puts before a route. Make one with `NewSigner` and keep it for the life of the app: it holds the keys, is safe for use by many goroutines and never changes. The zero value has no key: `SignURL` on it returns an error and `SignedURL` refuses it.

A signed URL names the method, the path, the query and the moment it stops being valid, and the signature is HMAC-SHA256 over those, so a URL signed for one path or one value does not verify for another. It does not say who followed the link and it does not make a link work once: whoever holds the URL may use it, as often as they like, until it expires. A link that must work once is tied to state its use changes, as [the guide](../guide/security.md#signed-links) shows.

### `seal.Signer.SignURL`

```go
func (s *Signer) SignURL[In any](route Route[In], in In, expires time.Time) (string, error)
```

SignURL returns the signed URL of a typed route for the values of `in`, valid until `expires`: the path and the query [`Route.URL`](./app.md#routeurl) builds, signed by `s` for the route's own method, then `expires` and `signature` added: `/files/7?expires=1767225600&name=a.pdf&signature=...`, the query sorted by name. The route and not a string says the method, the path and the query that are signed. Give the result to [`Request.PublicURL`](./middleware.md#requestpublicurl) for the absolute URL; the scheme, the host and a proxy's prefix are not signed, the path the app routes is. A URL signed for GET also opens a HEAD request; a URL signed for one method is a 403 on another.

`expires` is the moment the URL stops working, to the second. The zero time and a time before 1970 are refused, so no URL is signed for ever. There is no longest lifetime. A time already past is not refused, since signing does not know the app's clock; the URL is a 403 when followed. It allocates 10 times for a query of two parameters.

It returns an error for the mistakes `Route.URL` returns a `*LinkError` for, and for these: a `Signer` that is nil or has no key; a route that is not behind `SignedURL` (`the route is not behind SignedURL, so a signature on its URL protects nothing`); a route checked by another Signer than `s` (`its links would be a 403`); and an `expires` that is zero or before 1970.

<!-- compiles: decls -->

```go
type downloadIn struct {
	ID int64 `path:"id"`
}

func download(ctx context.Context, in downloadIn) (string, error) { return "the file", nil }

type downloads struct {
	signer *seal.Signer
	show   bites.Route[downloadIn]
}

func newDownloads(app *bites.App, signer *seal.Signer) *downloads {
	d := &downloads{signer: signer}
	d.show = app.Require(seal.SignedURL(signer)).Get("/files/{id}", download)
	return d
}

func (d *downloads) link(id int64) (string, error) {
	return d.signer.SignURL(d.show, downloadIn{ID: id}, time.Now().Add(15*time.Minute))
}
```

Guide: [signed links](../guide/security.md#signed-links). Decision: [ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md), [ADR 0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md).

## Sealed values

### `seal.NewSealer`

```go
func NewSealer[T any](purpose string, keys ...Key) *Sealer[T]
```

NewSealer makes the `Sealer` for one purpose. The first key seals and every key opens. Rotate a key in two deploys, as [session keys](#sessionsessionoptions): add the new key after the old one and deploy, then move it first and deploy. Drop the old one once the last value it sealed has expired or been sealed again. Each key is a [`Key`](#key), 32 random bytes from `crypto/rand`, kept out of the source. The purpose says what the value is for, as `"oauth-refresh-token"`: 1 to 64 visible ASCII characters, authenticated with the value and mixed into the key it is sealed with, so a value sealed for one purpose never opens as another. It panics, naming the line, when no key is given, a key is all zeros, two keys are equal, the purpose is empty, too long or not visible ASCII, or `T` does not read back what it writes as JSON (the types [`NewSessions`](#sessionnewsessions) refuses).

Decision: [ADR 0108](../adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md).

### `seal.Sealer`

```go
type Sealer[T any] struct{ /* unexported */ }
```

Sealer encrypts and signs values of type `T` for one purpose and opens them. Make one with `NewSealer` for each thing the application keeps secret and keep it for the life of the app: it holds the keys, is safe for use by many goroutines and never changes. The zero value has no key: `Seal` and `Open` on it return an error.

A sealed value is a string of base64url characters, safe in a URL, a cookie, a form and a text column, holding AES-256-GCM over the value's JSON and its expiry. It is secret and tamper-evident: whoever holds it reads nothing and changes nothing. It is not revocable one at a time: whoever holds the string may present it until it expires, and a value that must be revoked is a row, not a sealed string. The guide shows [what to seal and how](../guide/security.md#sealed-values).

### `seal.Sealer.Seal`

```go
func (s *Sealer[T]) Seal(v T, expires time.Time) (string, error)
```

Seal returns `v` sealed with the first key. `expires` is the moment the value stops opening, to the second; the zero `time.Time` means it never expires, which is right for a value kept in a column and wrong for one in a link or a cookie. A nonzero time before 1970 is refused; a time already past is not, because `Seal` does not know the app's clock, and the value is `ErrSealExpired` when opened. Each call makes a different string for the same value, so two seals cannot be compared; compare the opened values. It returns an error, naming what to change, for a `Sealer` that `NewSealer` did not make, an `expires` before 1970, a value that cannot be encoded as JSON and one whose JSON is longer than `SealMaxLen`.

### `seal.Sealer.Open`

```go
func (s *Sealer[T]) Open(ctx context.Context, text string) (T, error)
```

Open returns the value sealed in `text`, if a key of the `Sealer` made it for this purpose and it has not expired. The expiry is read on the app's clock through `Now(ctx)`, so a test moves it with `bitetest.Clock`. The error is `ErrSealInvalid` for a value that is not good, whatever the reason, and `ErrSealExpired` for one that is good and ran out; the second is returned only after the value opened. Returned from a handler as it is, they are a 403 and a 410 problem+json that name no key, purpose or value; the text of the error, for the log, says what was wrong. Only the text `Seal` wrote opens: another base64url spelling of the same bytes (an unused bit set, a line ending) is invalid, so a value made single use by remembering its text is one value. It looks at no more text than a value of `SealMaxLen` seals to.

### `seal.ErrSealInvalid`

```go
var ErrSealInvalid error
```

ErrSealInvalid is a value that does not open: not made by this `Sealer`'s keys, changed, sealed for another purpose, not text `Seal` wrote, longer than `SealMaxLen` allows, or not a `T`. Find it with `errors.Is`. As an answer it is a 403 whose message says the value was changed, made for something else or made with a key the app no longer has, and nothing more; the error's own text names the reason for the log.

### `seal.ErrSealExpired`

```go
var ErrSealExpired error
```

ErrSealExpired is a value that is authentic and whose expiry has passed. Find it with `errors.Is`. As an answer it is a 410 that says to ask for a new one. It is returned only after the value opened, so a forged value is never told it expired.

### `seal.SealMaxLen`

```go
const SealMaxLen = 64 << 10
```

SealMaxLen is the most JSON a sealed value may encode to: 64 KiB. `Seal` refuses a larger value, and `Open` refuses, without decoding it, a string longer than such a value seals to.

## Secrets and keys

### `Secret`

```go
type Secret struct {
	// Has unexported fields.
}
```

Secret is a value that must not reach a log, an error or an answer: a shared token, an API key, a database URL with its password. It holds its text in an unexported field, so `string(s)` does not compile, and it prints as `[secret]` under every `fmt` verb, in `slog` attributes, and in JSON and text encodings; the one way to read it is [`Reveal`](#secretreveal), a call a reader and a search can find. The zero Secret is empty: `Reveal` returns `""` and `APIKey` and `BearerToken` refuse it. A Secret compares with `==` byte by byte: to check a request's credential against one, use `APIKey` or `BearerToken`, which compare in constant time. `modules/config` fills a Secret field from the environment through `UnmarshalText`, which refuses the text `[secret]`: a Secret is never written, so a value read back from a cache or a job fails instead of holding the mask ([ADR 0108](../adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md)).

<!-- compiles: decls -->

```go
type Settings struct {
	Token   bites.Secret
	SignKey bites.Key
}

func fromSettings(s Settings) *bites.App {
	app := bites.New()
	app.Require(bites.BearerToken(s.Token)).Get("/jobs", func(ctx context.Context, in struct{}) (string, error) { return "ok", nil })
	_ = seal.NewSigner(s.SignKey)
	return app
}
```

### `NewSecret`

```go
func NewSecret(s string) Secret
```

NewSecret makes a Secret holding `s`. An empty `s` makes the zero Secret.

### `Secret.Reveal`

```go
func (s Secret) Reveal() string
```

Reveal returns the text of the Secret: the one place it leaves the type. Call it where the value is used (the Authorization header of an outgoing request, the password of a connection) and keep the result out of logs and errors.

### `Secret.String`

```go
func (s Secret) String() string
```

String is `[secret]`, so a Secret printed with `%s` or `%v` shows nothing.

### `Secret.GoString`

```go
func (s Secret) GoString() string
```

GoString is `[secret]`, so `%#v` shows nothing either.

### `Secret.Format`

```go
func (s Secret) Format(f fmt.State, verb rune)
```

Format writes `[secret]` under every verb, including `%x` and `%q`.

### `Secret.LogValue`

```go
func (s Secret) LogValue() slog.Value
```

LogValue is `[secret]`, so a Secret in a `slog` attribute is logged as nothing.

### `Secret.MarshalJSON`

```go
func (s Secret) MarshalJSON() ([]byte, error)
```

MarshalJSON writes the JSON string `"[secret]"`: a Secret in a struct that is encoded for an answer or a log never writes its text.

### `Secret.MarshalText`

```go
func (s Secret) MarshalText() ([]byte, error)
```

MarshalText writes `[secret]`, as `MarshalJSON` does.

### `Secret.UnmarshalText`

```go
func (s *Secret) UnmarshalText(text []byte) error
```

UnmarshalText sets the Secret to `text`, which is how `modules/config` fills a settings field from the environment. It never fails.

### `Key`

```go
type Key [32]byte
```

Key is 32 random bytes: what a `Signer`, a `Sealer` and `NewSessions` are made from. It is written in settings as 64 hexadecimal characters or as base64 (`openssl rand -hex 32`, `openssl rand -base64 32`), which `UnmarshalText` and `ParseKey` decode and check, so a key of the wrong length or all zeros is refused where the settings load and not when the first link is signed. The zero Key is all zeros, a placeholder: `NewSigner`, `NewSealer` and `NewSessions` refuse it. It prints as `[key]` under `%v`, `%s`, `%x` and `%#v`.

### `Key.String`

```go
func (k Key) String() string
```

String is `[key]`.

### `Key.GoString`

```go
func (k Key) GoString() string
```

GoString is `[key]`.

### `Key.Format`

```go
func (k Key) Format(f fmt.State, verb rune)
```

Format writes `[key]` under every verb, including `%x` and `%q`.

### `Key.LogValue`

```go
func (k Key) LogValue() slog.Value
```

LogValue is `[key]`, so a Key in a `slog` attribute is logged as nothing.

### `Key.MarshalJSON`

```go
func (k Key) MarshalJSON() ([]byte, error)
```

MarshalJSON writes the JSON string `"[key]"`: a Key in a struct that is encoded for an answer, a log or a debug dump never writes its bytes.

### `Key.MarshalText`

```go
func (k Key) MarshalText() ([]byte, error)
```

MarshalText writes `[key]`, as `MarshalJSON` does. `UnmarshalText` refuses that text, so a key is read only from the settings, never written back.

### `Key.UnmarshalText`

```go
func (k *Key) UnmarshalText(text []byte) error
```

UnmarshalText sets the Key from 64 hexadecimal characters or from base64 of 32 bytes (standard or URL alphabet, padded or not), as `ParseKey` does. The error names what is wrong and never holds the value.

### `ParseKey`

```go
func ParseKey(s string) (Key, error)
```

ParseKey reads a Key from 64 hexadecimal characters or from base64 of 32 bytes. It returns an error, naming what to write, for a text that is neither, for one that decodes to another length, and for one that decodes to all zeros. The error never holds the text.
