# Security

**Put security headers on every answer, authenticate with a Bearer token (a JWT through the `jwt` module), Basic auth or an API key through a Provider, limit requests per client or per user, keep a `Session` in a sealed cookie, seal what the application keeps secret, and refuse cross-site forgeries.**

**Reference:** [Security](../reference/security.md), [`jwt`](../reference/jwt.md), [`password`](../reference/password.md) · **Design:** [Security](../design/security.md)

Each piece is a constructor that refuses a configuration that cannot work when your program starts, and each refusal of a request is a problem+json answer like every other error ([errors](./errors.md)). None of them costs the typed request an allocation; a route with a `Session` pays for its cookie ([ADR 0003](../adr/0003-the-trade-budget.md)). The examples share these types:

<!-- compiles: decls -->
```go
type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Accounts stands in for the struct that owns a database pool.
type Accounts interface {
	ByTokenHash(ctx context.Context, hash string) (User, bool, error)
	ByPassword(ctx context.Context, name, password string) (User, bool, error)
}

type Profile struct {
	User User
}

func profile(ctx context.Context, in Profile) (User, error) { return in.User, nil }
```

## Behind a load balancer first

Rate limiting by address, HSTS and the access log all need the client's real address and scheme. Behind a balancer, name it with [`WithTrustedProxies`](../reference/app.md#withtrustedproxies), or every client has the balancer's address ([deploying](./deploying.md#behind-a-load-balancer)). With no proxy named, nothing a client sends can change its address.

## Security headers on every answer

**[`SecurityHeaders`](../reference/security.md#securityheaders) with no options is right for a JSON API.** It adds a `Content-Security-Policy` that lets nothing load and forbids framing, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Permissions-Policy: geolocation=(), camera=(), microphone=()`, `Cross-Origin-Resource-Policy: same-site`, and, when the request came over HTTPS, `Strict-Transport-Security` for a year.

<!-- compiles: body -->
```go
app.Use(bites.RequestID(), bites.SecurityHeaders())
```

```http
GET /users/7 HTTP/1.1

HTTP/1.1 200 OK
Content-Security-Policy: default-src 'none'; frame-ancestors 'none'
X-Frame-Options: DENY
X-Content-Type-Options: nosniff
Referrer-Policy: no-referrer
Permissions-Policy: geolocation=(), camera=(), microphone=()
Cross-Origin-Resource-Policy: same-site
Strict-Transport-Security: max-age=31536000
```

**Pages that serve HTML get their own policy on their own group**, because a header your handler sets is invisible to middleware, and a browser that receives two policies enforces both. The frame policy is the CSP's `frame-ancestors`, and `X-Frame-Options` follows it; a policy without `frame-ancestors` is refused, since it would leave the pages frameable.

<!-- compiles: body -->
```go
pages := app.Group("/app", bites.Use(bites.SecurityHeaders(bites.SecurityHeadersOptions{
	CSP:            "default-src 'self'; frame-ancestors 'self'",
	ReferrerPolicy: "strict-origin-when-cross-origin",
})))
_ = pages
```

**The cross-origin headers that change what a page may open or load are off until you ask.** `Cross-Origin-Opener-Policy` and `Cross-Origin-Embedder-Policy` are not sent by default, because `same-origin` cuts the reference to an OAuth or payment popup and `require-corp` blocks every cross-origin image or script that does not send `Cross-Origin-Resource-Policy: cross-origin`. A page group that needs cross-origin isolation (`SharedArrayBuffer`) asks for `same-origin` with `credentialless` or `require-corp`; `same-origin-allow-popups` keeps the popups and does not isolate; a page group that is a video call or a map turns the `Permissions-Policy` it needs on, or `NoPermissionsPolicy` off. The default `Cross-Origin-Resource-Policy: same-site` stops another site from loading your answers as an image or script, and does not touch a `fetch` under CORS; give `cross-origin` for an avatar or widget script other sites embed.

<!-- compiles: body -->
```go
isolated := app.Group("/studio", bites.Use(bites.SecurityHeaders(bites.SecurityHeadersOptions{
	CSP:                       "default-src 'self'; frame-ancestors 'self'",
	CrossOriginOpenerPolicy:   "same-origin",
	CrossOriginEmbedderPolicy: "credentialless",
	PermissionsPolicy:         "camera=(self), microphone=(self), geolocation=()",
})))
_ = isolated
```

## Authenticating a caller

**Authenticating says who is calling; a [policy](./policies.md) says who may call each route.** Every route states one, or `Public()`, or it does not start ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)); a policy asks for the type your auth Provider makes, so a caller with no credential is the Provider's 401 and one who is not allowed the policy's 403.

**An auth Provider reads the credential; your function decides whether it is good.** [`BearerAuth`](../reference/security.md#bearerauth) reads `Authorization: Bearer ...`, calls your function with the token, and gives your type to every Input that asks for it. The function is best a method of the service that owns the accounts, given as a method value as a handler is ([ADR 0014](../adr/0014-services-are-plain-go-values.md)). A route whose Input has a `User` field and no Provider covering it is refused at Registration ([providers](./providers.md)).

<!-- compiles: decls -->
```go
// Auth decides whether a credential is good; its methods are given to the auth Providers.
type Auth struct {
	accounts Accounts
}

func (a *Auth) VerifyToken(ctx context.Context, token string) (User, error) {
	sum := sha256.Sum256([]byte(token))
	u, ok, err := a.accounts.ByTokenHash(ctx, hex.EncodeToString(sum[:]))
	switch {
	case err != nil:
		return User{}, err // the store failed: a 500, and the client keeps its token
	case !ok:
		return User{}, bites.ErrInvalidCredentials // a 401 with error="invalid_token"
	}
	return u, nil
}
```

<!-- compiles: body -->
```go
var accounts Accounts // your database
auth := &Auth{accounts: accounts}
app.Provide(bites.BearerAuth(auth.VerifyToken))
app.Get("/me", profile)
```

What a client gets:

```http
GET /me HTTP/1.1

HTTP/1.1 401 Unauthorized
WWW-Authenticate: Bearer realm="api"
Content-Type: application/problem+json

{"title":"Unauthorized","status":401,"detail":"a Bearer token is required"}
```

- **An error that wraps [`ErrInvalidCredentials`](../reference/security.md#errinvalidcredentials)** is a 401 with `error="invalid_token"`, which an OAuth client reads as "refresh the token".
- **A status error** is the answer as it is: return `bites.Forbidden("...")` for a token without the scope.
- **Any other error** is a 500: your verifier could not decide. A 401 there would tell every client its token is wrong whenever the database is down.
- A malformed header (the `Bearer` scheme with no token or with characters a token cannot hold, or two `Authorization` headers) is a 400; a request with no Bearer credential at all is the 401 above. The token is never logged and never written in an answer.

**An API key** in its own header is [`APIKeyAuth`](../reference/security.md#apikeyauth), and **Basic auth** is [`BasicAuth`](../reference/security.md#basicauth), whose function gets the user-id and the password:

<!-- compiles: decls -->
```go
func (a *Auth) VerifyPassword(ctx context.Context, name, password string) (User, error) {
	u, ok, err := a.accounts.ByPassword(ctx, name, password) // compare hashes in constant time
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, bites.ErrInvalidCredentials
	}
	return u, nil
}
```

<!-- compiles: body -->
```go
auth := &Auth{}
app.Provide(bites.BasicAuth(auth.VerifyPassword, bites.AuthOptions{Realm: "admin"}))
```

Look keys and tokens up by a hash of them, so what you store is not a secret and nothing compares a secret byte by byte. Serve Basic auth only over HTTPS: it sends the password with every request.

### Accepting a token or an API key

**[`AnyAuth`](../reference/security.md#anyauth) is one Provider of several credentials.** Give it the Providers, each of one type; the first whose credential the request carries runs:

<!-- compiles: decls -->
```go
func (a *Auth) VerifyKey(ctx context.Context, key string) (User, error) {
	sum := sha256.Sum256([]byte(key))
	u, ok, err := a.accounts.ByTokenHash(ctx, hex.EncodeToString(sum[:]))
	if err != nil || !ok {
		return User{}, errors.Join(err, bites.ErrInvalidCredentials)
	}
	return u, nil
}
```

<!-- compiles: body -->
```go
auth := &Auth{}
app.Provide(bites.AnyAuth(bites.BearerAuth(auth.VerifyToken), bites.APIKeyAuth(auth.VerifyKey)))
```

- **The first credential sent decides.** A request with a Bearer token runs the token's verifier, one with only `X-API-Key` runs the key's, one with both runs the token's and ignores the key.
- **A credential that is not good is its own answer.** An expired token is a 401 with `error="invalid_token"` even when a good key is also sent: the next alternative is not tried.
- **A request with none** is a 401 whose `WWW-Authenticate` names each scheme, once a line.

### A route for signed-in and anonymous callers

**Ask for `bites.Opt[User]` instead of `User`.** The route then runs the `User` Provider only when the request carries its credential, and the field is absent when it does not:

<!-- compiles: decls -->
```go
type Article struct {
	Path   struct{ ID int64 }
	Reader bites.Opt[User]
}

func article(ctx context.Context, in Article) (bites.Text, error) {
	if u, ok := in.Reader.Get(); ok {
		return bites.Text{Body: "the article, with " + u.Name + "'s notes"}, nil
	}
	return bites.Text{Body: "the article"}, nil
}
```

A credential that is sent and not good is still a 401, never an anonymous request: a client with an expired token learns to refresh it. Where a proxy in front of the app (oauth2-proxy, IAP, Cloudflare Access) adds its own `Authorization: Bearer` that was never the app's, say which tokens are the app's with `AuthOptions.Recognise`: a token it returns false for is as if none was sent, so the optional form is absent and the next credential is tried, and a token it returns true for that is not good is still a 401: `bites.BearerAuth(verify, bites.AuthOptions{Recognise: func(t string) bool { return strings.HasPrefix(t, "bts_") }})`. This works for a Provider made by `BearerAuth`, `BasicAuth`, `APIKeyAuth`, `AnyAuth` or `CustomAuth`, since the framework must know where the credential would be. A route that asks for both `User` and `Opt[User]` is refused at Registration: the credential is required there.

### A Provider you wrote, in the API document

**Give your own auth Provider to [`CustomAuth`](../reference/security.md#customauth) with the [`SecurityScheme`](../reference/security.md#securityscheme) it reads.** It runs as it is; the document states the scheme, and `AnyAuth` and an `Opt` field can use it:

<!-- compiles: decls -->
```go
func (a *Auth) FromSessionCookie(ctx context.Context, req bites.Request, _ struct{}) (User, error) {
	return User{}, bites.Unauthorized("no session") // read the cookie and find the session
}
```

<!-- compiles: body -->
```go
auth := &Auth{}
app.Provide(bites.CustomAuth(bites.SecurityScheme{Type: "apiKey", In: "cookie", Name: "sid"}, auth.FromSessionCookie))
```

The scheme is your word for what your Provider reads; the framework cannot check it. `Type` is `"http"` (with `Scheme`, and `BearerFormat` such as `"JWT"`), `"apiKey"` in a header or a cookie, `"mutualTLS"` for a client certificate, or `"openIdConnect"` with the discovery URL. The Provider may have dependencies, as any Provider: the user read from a session (below) asks for the `Session` and is still given to `CustomAuth`. Only a Provider with none can be an `AnyAuth` alternative or made optional by an `Opt` field.

### Verifying a JWT

The core parses no token. The [`jwt` module](../reference/jwt.md) is a verifier whose `Verify` method is the function `BearerAuth` takes ([ADR 0062](../adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md)):

```go
import "github.com/nevindra/bites/modules/jwt"

type Claims struct {
	Subject string     `json:"sub"`
	Scope   jwt.Scopes `json:"scope"` // reads "a b" and ["a","b"]
}

v := jwt.New[Claims](jwt.Config{
	Keys:      jwt.JWKS("https://id.example.com/.well-known/jwks.json", jwt.JWKSOptions{}),
	Issuers:   []string{"https://id.example.com"},
	Audiences: []string{"orders-api"},
	Clock:     app.Clock(),
})
app.Provide(bites.BearerAuth(v.Verify))
```

- **The key decides the algorithm.** A key is made with `jwt.HS256`, `jwt.RS256` or `jwt.ES256`, and a token whose header names another algorithm, `none` included, is refused before its signature is read.
- **Keys rotate by `kid`.** `jwt.Keys(old, new)` holds a fixed set, and a token must name its key when there are several; `jwt.JWKS` fetches your identity provider's set on the first token, again after an hour, and when a token names a key it lacks, at most once a minute whatever clients send.
- **The claims.** `exp` is required; `exp`, `nbf` and `iat` are checked on the app's clock with 30 seconds of leeway (`Leeway`), and `iss` and `aud` when `Issuers` and `Audiences` are not empty: the token's `iss` must be one of the list and its `aud` must hold one of the other. Give both whenever the key set is shared with other services. The payload is then decoded into your type.
- **Scopes.** Give the claim the type `jwt.Scopes` and a Policy asks `c.Scope.Has("orders:write")`, whether the provider sends `scope` as a string or `scp` as an array. Roles in a nested object (Keycloak's `realm_access.roles`) are a field of your own type. The module verifies tokens and does not issue them; a browser's sign-in is a session.
- **The answers.** A bad, expired or foreign token is a 401 with `error="invalid_token"`; a key set endpoint that is down is a 500, logged, and clients keep their tokens.

The `jwt` module uses the standard library's crypto and, for `JWKS`, `net/http`. Add it with `go get github.com/nevindra/bites/modules/jwt` (until the first release tags the modules, from inside the repository; see [the API documentation UI](./api-docs-ui.md) for the same caveat).

### What the API document says about it

The [OpenAPI document](./openapi.md) reads the security of each route from what the route runs ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)): a route whose Input asks for the `User` that `BearerAuth` provides has `security: [{"bearerAuth": []}]` and a 401, `APIKeyAuth` is an `apiKeyAuth` scheme naming its header, `BasicAuth` is `basicAuth`; an `AnyAuth` lists each of its credentials as an alternative (`[{"bearerAuth": []}, {"apiKeyAuth": []}]`), an `Opt` field adds the empty one (`[{"bearerAuth": []}, {}]`), and a `CustomAuth` states its scheme; a route behind a `limit.Rate` has a 429 and one behind `CSRF` a 403 on its POST, PUT, PATCH and DELETE. A Provider you write yourself and do not give to `CustomAuth` is not recognised, so its routes have no `security` in the document.

**A permission for every route, refused at start when one is missing, is [`UseEach`](../reference/middleware.md#useeach).** An authorization check keyed on the operation ID, with an exempt list and an audit row of the final status, is written once and built for each route; a route without an entry stops the program instead of being served open, and that includes the API document and the metrics page, which the function sees marked `Builtin`. See [Default-deny: a middleware built for each route](./middleware.md#default-deny-a-middleware-built-for-each-route).

## Storing passwords

The [`password` module](../reference/password.md) hashes with argon2id and checks in constant time, in three methods of a `Hasher` and no options ([ADR 0100](../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md)). The Input bounds the field with a type of yours, so a password too long for the module is a 400 naming the field and never reaches it:

```go
import "github.com/nevindra/bites/modules/password"

var passwords password.Hasher // one for the program: it holds the bound on memory

type Secret string

func (Secret) Length() (min, max int) { return 8, password.MaxLen }

type SignUp struct {
	Body struct {
		Email    string `json:"email"`
		Password Secret `json:"password"`
	}
}

// sign-up: store the hash, never the password
hash, err := passwords.Hash(ctx, string(in.Body.Password))

// sign-in
res, err := passwords.Check(ctx, string(in.Body.Password), user.PasswordHash)
switch {
case err != nil: // the stored value is damaged or not argon2id: log it, answer 500
case !res.OK: // a wrong password is not an error: answer 401
case res.NewHash != "": // right, but stored with weaker parameters: store res.NewHash
}
```

For an e-mail that has no account, pass `""` as the stored hash (a lookup that finds nothing gives you the zero value): the check takes as long as for a real account, is never OK, and you answer the same 401.

- **A wrong password is `Result{}` and a nil error.** An error is always about the stored hash (`ErrMalformed`, `ErrUnsupported`), the input (`ErrTooLong`, `ErrEmpty`) or the context.
- **The hash carries its parameters** (`$argon2id$v=19$m=65536,t=3,p=1$salt$key`), so keep it whole in one text column. When a release raises the parameters, `Check` hands back a `NewHash` for the old rows at the user's next sign-in and one `UPDATE` stores it; there is no migration. Users imported from another system (bcrypt, say) are read through `Hasher.Legacy`, a function that returns a `password.Verifier` for the hashes it knows, and they get a `NewHash` at their first sign-in too.
- **Each hash takes about 70 ms and 64 MiB**, and a `Hasher` runs at most 4 at once (or `GOMAXPROCS`, when lower; the bound is fixed), so a flood of sign-ins is a queue and not an out-of-memory. Pass the request's context: a client that leaves stops waiting. Put a [rate limit](#limiting-requests) under the sign-in route, per account as well as per address.
- **Do not skip the check for an account that does not exist.** An answer that is faster for an unknown e-mail tells an attacker who is registered. When the lookup finds no user, call `passwords.Check(ctx, password, "")`: it takes as long as a `Check` against a real hash, never reports OK, and you answer the same 401.
- **The password is its bytes.** It is not trimmed or Unicode-normalised, and a stored hash that asks for more than 128 MiB, 8 passes or 16 lanes is refused, since the column may have been written by someone else.

## Limiting requests

**A [`limit.Rate`](../reference/limit.md#limitrate) gives each client a bucket**: `Limit` requests a `Period` on average, `Burst` at once. It is a middleware itself, and it keys by the client's address, an IPv6 client by its /64, and on the app it also counts 404s, so a client scanning paths is limited too.

<!-- compiles: body -->
```go
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute, Burst: 100})
app.Use(perIP)
```

Every allowed answer says what is left, and the request over the limit is a 429 that goes no further:

```http
HTTP/1.1 200 OK
RateLimit-Policy: "api";q=600;w=60
RateLimit: "api";r=99;t=1

HTTP/1.1 429 Too Many Requests
Retry-After: 1
RateLimit-Policy: "api";q=600;w=60
RateLimit: "api";r=0;t=1
Content-Type: application/problem+json

{"title":"Too Many Requests","status":429,"detail":"the rate limit is reached; retry after 1 s"}
```

**A limit per user goes in the Provider that knows the user**, because middleware runs before any Provider. Authenticate, then call [`Allow`](../reference/limit.md#limitrateallow) and return its error; every route that asks for the user is then limited per user:

<!-- compiles: decls -->
```go
func limitedUsers(auth *Auth, perUser *limit.Rate) bites.AuthProvider[User, struct{}] {
	bearer := bites.BearerAuth(auth.VerifyToken)
	return bites.CustomAuth(bites.SecurityScheme{Type: "http", Scheme: "bearer"}, func(ctx context.Context, req bites.Request, deps struct{}) (User, error) {
		u, err := bearer.Call(ctx, req, deps)
		if err != nil {
			return User{}, err
		}
		return u, perUser.Allow(ctx, strconv.FormatInt(u.ID, 10))
	})
}
```

[`bearer.Call`](../reference/security.md#authprovidercall) runs the Provider `BearerAuth` made from inside your own, and [`CustomAuth`](../reference/security.md#customauth) keeps the Bearer scheme and its 401 in the API document for the Provider that wraps it.

**A limit by a key in the body goes in the handler**, which is the only code that reads the body: a sign-in limited per email calls `Allow` with the email it decoded and returns its error, which is the same 429:

<!-- compiles: decls -->
```go
type SignIn struct{ Email, Password string }

func signIn(perEmail *limit.Rate) func(context.Context, struct{ Body SignIn }) (bites.NoContent, error) {
	return func(ctx context.Context, in struct{ Body SignIn }) (bites.NoContent, error) {
		if err := perEmail.Allow(ctx, strings.ToLower(in.Body.Email)); err != nil {
			return bites.NoContent{}, err
		}
		return bites.NoContent{}, nil // check the password
	}
}
```

The API document lists the 429 of a limiter given with `Use` by itself, but it cannot see a call inside a Provider or a handler: give the routes that ask for the user [`ErrorStatuses(429)`](../reference/openapi.md#errorstatuses), and their 429 is documented as the rate limit's answer, with `Retry-After` and `RateLimit` (the group in the example below does).

The in-memory store holds at most `MaxKeys` keys (100,000 by default, about 5 MB), so a client that rotates keys cannot grow it. **Several instances of the app each count on their own**: with the in-memory store, N instances allow N times the limit, and a sign-in, an emailed code or an invitation limit is a security control that should hold for the application. Give the limiter a shared [`limit.Store`](../reference/limit.md#limitstore) to share its buckets. With Postgres it is the module [`pgratelimit`](../reference/pgratelimit.md): one table, one statement and one round trip for each limited request, the key kept only as a hash. One store serves every limiter: each `limit.Rate` gives the store its `Name` with every take, so one email limited for sign-in and for invitations is two buckets. Two limiters of one `Name` that the app is given are refused at Registration, naming both places; a limiter used only through `Allow` runs inside a handler, which Registration cannot see, so give it a `Name` no other limiter has:

```go
store := pgratelimit.New(pgratelimit.Options{DB: pool})
app.Service(store.Service()) // deletes the rows of buckets that have been full for a while
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
invites := limit.NewRate(limit.RateOptions{Name: "invite", Limit: 20, Period: time.Hour, Store: store})
```

Make its table with `pgmigrate.Run(ctx, pool, store.Migrations())` before the app starts ([Migrating the database](./migrations.md)). Keep the cheap in-memory limit by address first (`app.Use` with a limiter that has no `Store`) so a flood is stopped before it reaches the database, and use the shared store for the limits that must hold across instances. The time a bucket is measured on is the app's clock, so keep the instances' clocks within a second of each other (NTP): a skew of `s` moves a limit by `s` of bucket. The table is `UNLOGGED`, so a crash or failover of Postgres resets every limit once. A store's error is a 500: if you would rather let requests through while the database is down, make your store say so.

**With Redis or Valkey, it is the module [`redisratelimit`](../reference/redisratelimit.md)**, which takes the application's `redis.UniversalClient` and needs no table and no Service, because Redis deletes a bucket when its TTL ends. A limit is one Lua script and one round trip, the key kept only as a hash, and one store serves every limiter as above:

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := redisratelimit.New(redisratelimit.Options{Client: client})
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
```

Give the server `maxmemory-policy noeviction` (or room): a Redis that evicts buckets resets limits, and one that restarts without persistence resets them once.

## Keeping a session

**A [`Session`](../reference/security.md#session) is a value of your type kept for a browser in a cookie sealed with AES-256-GCM.** Make the [`Sessions`](../reference/security.md#sessions) once with your keys and give its `Load` to `Provide`; an Input field of type `Session[T]` then holds the session.

<!-- compiles: decls -->
```go
type Cart struct {
	Items []string `json:"items"`
}

type AddItem struct {
	Cart bites.Session[Cart]
	Body struct{ Item string }
}

func addItem(ctx context.Context, in AddItem) (bites.OK[Cart], error) {
	cart := in.Cart.Value
	cart.Items = append(cart.Items, in.Body.Item)
	cookie, err := in.Cart.Save(ctx, cart)
	if err != nil {
		return bites.OK[Cart]{}, err
	}
	return bites.OK[Cart]{Body: cart, Cookies: []bites.SetCookie{cookie}}, nil
}
```

<!-- compiles: body -->
```go
var keys [][]byte // 32 random bytes each, from your secret store
carts := bites.NewSessions[Cart](bites.SessionOptions{Keys: keys})
app.Provide(carts.Load)
app.Post("/cart", addItem)
```

**Changing the session is returning the cookie [`Save`](../reference/security.md#sessionsave) gives you**, in the answer's `Cookies`, as with any cookie. Nothing is written behind your handler: the answer is your return value, and a handler that returns an error sets no cookie. A request with no cookie, a forged one or an expired one is a new session (`IsNew()` true, `Value` zero), never an error.

```http
HTTP/1.1 200 OK
Set-Cookie: __Host-session=5Xq...; Path=/; Max-Age=86400; HttpOnly; Secure; SameSite=Lax
```

- **The cookie is safe by default**: `HttpOnly`, `Secure`, `SameSite=Lax`, and the `__Host-` prefix, which a browser accepts only from this host over HTTPS, so a sibling subdomain cannot plant one. Browsers treat `localhost` as secure, so development over plain HTTP works.
- **The session lives `MaxAge`** (24 hours) from its last `Save`, and the expiry is sealed inside, so a cookie kept longer does not keep the session. To make it slide, see [a sliding session](#a-sliding-session).
- **Keys rotate**: put the new key first, keep the old one after it until the longest session has expired, then drop it.
- **A cookie holds 4096 bytes.** `Save` returns an error rather than a cookie the browser would drop; keep less, or give a [`SessionStore`](../reference/security.md#sessionstore).
- **At login, call [`Renew`](../reference/security.md#sessionrenew)**, and at logout [`Clear`](../reference/security.md#sessionclear). With a store, `Renew` moves the session to a new id and `Clear` deletes it at once; without one, a cookie copied before `Clear` still opens until it expires, so a session that must be revocable needs a store.

**To end every session of one user, state the owner and use a store that can find it.** Give the session type a `SessionOwner` method on the value receiver, and a [`Store`](../reference/security.md#ownersessionstore) that implements `OwnerSessionStore` (`SaveOwned` records the owner, `DeleteOwner` forgets every session of one). [`RevokeOwner`](../reference/security.md#sessionsrevokeowner) then ends them all and returns how many:

<!-- compiles: decls -->
```go
func (l Login) SessionOwner() string { return strconv.FormatInt(l.UserID, 10) }

func revoke(ctx context.Context, logins *bites.Sessions[Login], userID int64) (int, error) {
	return logins.RevokeOwner(ctx, strconv.FormatInt(userID, 10))
}
```

`NewSessions` refuses a type that states an owner with no store (a cookie sealed with no store cannot be revoked) or with a store that cannot keep owners, so the revocation never silently reaches nothing. Disable the user in your own database first and make the `User` Provider refuse a disabled user on every request: a request that was already running can save its session back after the revocation, and the Provider is what refuses it. A user's open WebSockets are closed by the same handler, with [`SocketOwners`](./websockets.md#closing-every-socket-of-one-user).

**To sign out everywhere else, for a password change, call [`RevokeOthers`](../reference/security.md#sessionrevokeothers) on the session in hand.** It ends every other session of the same user and keeps this one, so the browser needs no new cookie and the handler returns none. Do not end all and save again: between the two the browser's id is gone and its next request is a 401. Call it before `Renew` if you renew the id too, because after `Renew` the old id is not in the store and `RevokeOthers` returns an error rather than end the wrong sessions.

<!-- compiles: decls -->
```go
func signOutElsewhere(ctx context.Context, login bites.Session[Login]) (int, error) {
	return login.RevokeOthers(ctx) // n other sessions ended; this one stays
}
```

**With Postgres, the store is the module [`pgsession`](../reference/pgsession.md).** It is an `OwnerSessionStore` over the application's `pgxpool.Pool` that keeps only the SHA-256 of each id; make its table with `pgmigrate.Run(ctx, pool, store.Migrations())` before the app starts and register `store.Service()`, which deletes expired rows:

```go
store := pgsession.New(pgsession.Options{DB: pool})
app.Service(store.Service())
logins := bites.NewSessions[Login](bites.SessionOptions{Keys: keys, Store: store})
```

**With Redis or Valkey, the store is the module [`redissession`](../reference/redissession.md).** It is an `OwnerSessionStore` over the application's `redis.UniversalClient` that keeps only the SHA-256 of each id and of each owner and gives each session a TTL, so Redis deletes it when it ends and nothing is registered or created:

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := redissession.New(redissession.Options{Client: client})
logins := bites.NewSessions[Login](bites.SessionOptions{Keys: keys, Store: store})
```

Sessions are revoked at once, as with Postgres, so do not read them from replicas, and give the server `maxmemory-policy noeviction` (or room): a Redis that evicts signs users out. The application's own transaction cannot include a Redis write, so the atomic password change below is the Postgres store's.

**A password change that must end the sessions atomically runs `DeleteOwner` in the application's transaction:** run it on `store.On(tx)`, a store bound to the transaction as a value, and the sessions end when the transaction commits and not before, so a rollback leaves them alive. A call on `store` itself runs on the pool, so forgetting the binding is a call you can see. The empty `keep` ends every session of the owner, this one too, so the handler signs the user in again with `Renew` once the transaction has committed:

```go
err := pg.Tx(ctx, pool, pg.TxOptions{}, func(tx pg.DB) error {
	// UPDATE users SET password_hash = $1 WHERE id = $2, run on tx
	_, err := store.On(tx).DeleteOwner(ctx, in.S.Value.UserID, "")
	return err
})
if err != nil {
	return bites.NoContent{}, err
}
c, err := in.S.Renew(ctx, in.S.Value) // the caller is signed in again, with a new id
return bites.NoContent{Cookies: []bites.SetCookie{c}}, err
```

### A sliding session

A session lives `MaxAge` from its last `Save`, so one that is only read ends `MaxAge` after login however busy the user is. Set `RefreshAfter` and the framework moves the expiry of a session when a request opens one that was saved longer ago than that; `MaxAge/2` is the usual value:

```go
carts := bites.NewSessions[Cart](bites.SessionOptions{
	Keys:         keys,
	MaxAge:       24 * time.Hour,
	RefreshAfter: 12 * time.Hour, // a session in use lives 24 hours from its last use
})
```

The new cookie is added to the answer only when its status is under 400 and the handler set no cookie of the session's name, so a `Save`, `Renew` or `Clear` of yours wins and a logout stays a logout. With a store the row keeps its id and gets the new expiry through `SessionStore.Touch`, which creates nothing: a session that was revoked while the request was in flight (`RevokeOwner`, "sign out everywhere") stays revoked and gets no new cookie. To hang a row off the browser's session (a push subscription that ends with the cookie session), key it on a hash of `Session.StoreID()`. A refresh that fails is logged at Warn and the request goes on. `NewSessions` refuses a value that is negative or not under `MaxAge`; zero (the default) never refreshes. A refresh racing a revocation can put a deleted session back, like a `Save`: keep the `User` Provider refusing a disabled user on every request.

A route that needs a signed-in user asks for `User`, and the `User` Provider needs the session and answers 401 when it is new:

<!-- compiles: decls -->
```go
type Login struct {
	UserID int64 `json:"user_id"`
}

func userFromSession(_ context.Context, _ bites.Request, deps struct{ S bites.Session[Login] }) (User, error) {
	if deps.S.IsNew() {
		return User{}, bites.Unauthorized("sign in first")
	}
	return User{ID: deps.S.Value.UserID}, nil
}
```

**Give that Provider to `CustomAuth`, so the API document states the session cookie as the credential of every route that asks for `User`**, with its 401. Without it the document cannot tell that a Provider you wrote reads a credential, and the routes look public:

<!-- compiles: body -->
```go
app.Provide(bites.CustomAuth(bites.SecurityScheme{Type: "apiKey", In: "cookie", Name: "__Host-session"}, userFromSession))
```

## Refusing cross-site forgeries

**A route a browser authenticates with a cookie needs [`CSRF`](../reference/security.md#csrf)**, or another site's page can make the browser send a request with your user's cookie. List the origins your pages are served from, your own included:

<!-- compiles: body -->
```go
app.Use(bites.CSRF(bites.CSRFOptions{Origins: []string{"https://app.example.com"}}))
```

**An app with forms and WebSockets lists its pages once.** `CSRFOptions.Origins` left empty reads the origins of [`WithAllowOrigins`](../reference/websocket.md#withalloworigins), the same list the app's WebSocket routes use, so adding a page's origin admits its forms and its sockets together and the two cannot drift apart:

<!-- compiles: decls -->
```go
func oneList() *bites.App {
	app := bites.New(bites.WithAllowOrigins("https://app.example.com", "https://admin.example.com"))
	app.Use(bites.CSRF(bites.CSRFOptions{})) // reads the app's list
	return app
}
```

`CSRF` with no origins on an app with no list, or with `WithAllowAnyOrigin()`, panics where it is given to the app. A list given to `CSRF` is its own and is not compared with the app's; `AllowOrigins` on a socket route or group narrows the app's list and must be within it. [`CORS`](./first-party-middleware.md) never takes the app's list: it lets another origin read answers, which is a different trust, so its `Origins` stay explicit.

- `GET`, `HEAD`, `OPTIONS` and `TRACE` pass. Keep them free of state changes.
- A request with no cookie and no Basic credentials passes: a Bearer-token client behind the same app is untouched. The exception is a sign-in form posted from another site: a form's body (urlencoded, multipart or `text/plain`) with no `Authorization`, from an origin the browser says is not listed, is a 403 even with no cookie, since a page elsewhere could sign the browser in to the attacker's account (login CSRF). So put `CSRF` on the sign-in route too; nothing more is needed.
- A browser says where a request came from in `Sec-Fetch-Site` and `Origin`, which no page can forge: same-origin passes, a listed origin passes, any other site is a 403.
- A client that sends neither header (an old browser, a script with a cookie jar) must send the `__Host-csrf` cookie's value back in `X-CSRF-Token`. The middleware gives the cookie on the first safe request, and the cookie is readable by your page's script for that purpose:

```js
fetch("/transfer", {
  method: "POST",
  headers: { "X-CSRF-Token": document.cookie.match(/__Host-csrf=([^;]+)/)[1] },
  body: JSON.stringify({ amount: 10 }),
})
```

**A plain HTML form, with no script, passes by the browser's own headers.** The token is read only from the `X-CSRF-Token` header, never from a form field, and a form cannot set a header; it needs none, because every current browser sends `Origin` on a form's POST, and `Sec-Fetch-Site` as well. A request a test builds sends neither, so a test of a form route behind `CSRF` sends what the browser would, or it gets the 403 `the request has no Origin, and its CSRF token is missing or does not match`:

<!-- compiles: decls -->
```go
func postEventForm(srv *bitetest.Server, session string) bitetest.Response {
	return srv.Do(bitetest.Request{Method: "POST", Target: "/events", Body: []byte("name=Gala"), Header: map[string][]string{
		"Content-Type":   {"application/x-www-form-urlencoded"},
		"Sec-Fetch-Site": {"same-origin"},
		"Cookie":         {"__Host-session=" + session},
	}})
}
```

Put `CORS` before `CSRF`, so that a refused request still carries the CORS headers and your page can read the 403.

## Signed links

**A link that must not be forged, or kept past its time, is a URL you sign with a [`Signer`](../reference/security.md#signer) and a route checks with [`SignedBy`](../reference/security.md#signedby).** A download, an address confirmation, an unsubscribe, a password reset you deliver yourself: bites sends no mail, so it makes the link and you send it. Make the `Signer` once from keys of 32 random bytes kept outside the source, and give it to the route; the check runs before the Input is decoded, so an unsigned URL learns nothing about the route.

<!-- compiles: decls -->
```go
type fileIn struct {
	Path  struct{ ID int64 }
	Query struct{ Name string }
}

func serveFile(ctx context.Context, in fileIn) (string, error) { return in.Query.Name, nil }

func fileApp(key []byte) (*bites.App, *bites.Signer, bites.Route[fileIn]) {
	signer := bites.NewSigner(key)
	app := bites.New()
	// The signature is the check: whoever holds a link signer made may follow it, so the route
	// runs no policy of its own.
	file := app.Get("/files/{id}", serveFile, bites.SignedBy(signer), bites.Public())
	return app, signer, file
}

// fileLink is the link to put in a mail: good for 15 minutes. The Route the route method returned
// says the method, the path and the query that are signed.
func fileLink(signer *bites.Signer, file bites.Route[fileIn], id int64, name string) (string, error) {
	return signer.SignURL(file, func(in *fileIn) { in.Path.ID = id; in.Query.Name = name }, time.Now().Add(15*time.Minute))
}
```

`SignURL` takes the `Route` that the route method returned ([routing](./routing.md#linking-to-a-route)), so the signed method, path and query are the route's own, and it is refused when the route is not `SignedBy` or is `SignedBy` another `Signer`. `Sign(method, path, query, expires)` is the same signing for a path no `Route` names, a mounted handler or a `Static` prefix.

`SignURL` returns `/files/7?name=a.pdf&expires=1767225600&signature=...`. The expiry is required and is the moment the link stops, as a `time.Time`; there is no link that lasts for ever and no default. A request whose URL is changed in any way (another id, another value, an added parameter, another method, a later expiry) is a **403**; one with a good signature past its expiry is a **410** that says when it expired, so your page can offer a new link. The 403 does not say which part was wrong. The expiry is read on the app's clock, so a test moves it:

<!-- compiles: decls -->
```go
func linkExpires(t *testing.T) {
	clk := bitetest.NewClock()
	signer := bites.NewSigner(bytes.Repeat([]byte{7}, bites.SignKeyLen))
	app := bites.New(bites.WithClock(clk))
	app.Get("/files/{id}", serveFile, bites.SignedBy(signer), bites.Public())
	srv := bitetest.Start(t, app)

	u, _ := signer.Sign("GET", "/files/7", url.Values{"name": {"a.pdf"}}, clk.Now().Add(time.Hour))
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 {
		t.Fatalf("a fresh link: %d", r.Status)
	}
	clk.Advance(time.Hour)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 410 {
		t.Fatalf("an expired link: %d", r.Status)
	}
}
```

- **The method, the path and the query are signed.** A link signed for `"GET"` also opens a HEAD request and no other method; a one-click unsubscribe (a POST) is signed for `"POST"`. The path is the one your app routes, percent-encoded as the client will send it, and the query is as `url.Values.Encode` writes it. A mail client or proxy that re-encodes the URL breaks the signature, so test the link through the path it will take.
- **The host is not signed.** Behind a proxy, sign the path the app routes and give the result to [`Request.PublicURL`](../reference/middleware.md#requestpublicurl), which adds the scheme, the host and the proxy's prefix. In a mail sent by a worker with no request, write the public address of the site yourself in front of the signed path.
- **`expires` and `signature` are the framework's query parameters.** A Query section or a Provider that reads either is refused when the route is registered, `Sign` refuses a query that holds them, and `RejectUnknownQueryKeys` lets them through. The API document lists them as required and states the 403 and the 410.
- **Rotate keys as you do for sessions.** `bites.NewSigner(newKey, oldKey)` signs with `newKey` and still accepts links made with `oldKey`; drop `oldKey` once the last link it signed has expired. Dropping a key voids every link it signed, which is how you revoke all of them. Use a key of its own for links, not the one for `NewSessions`.
- **Keep the lifetime short.** There is no longest lifetime, and nothing makes a long one safe: a link is a bearer token, used by whoever holds it, a mail scanner and a proxy's log included. Minutes for a reset or a confirmation, hours for a download. The link opens a page that should send `Referrer-Policy: no-referrer`, which `SecurityHeaders` does by default, so it is not passed on to another site.

**A signed link is not used once.** Until it expires, anyone who holds the URL can use it as often as they like, and a mail scanner often follows a link before the person does. A link that must work once is tied to state that its use changes: put in its signed query a value that your handler compares with the value now, and the change the link makes kills it.

<!-- compiles: decls -->
```go
// resetLink signs a stamp of the password hash into the link, so the link dies when the password
// changes: the handler compares the stamp in the link with the stamp of the hash it loads. The
// stamp hashes the whole hash, because every argon2id hash starts with the same characters.
func resetLink(signer *bites.Signer, userID, passwordHash string) (string, error) {
	sum := sha256.Sum256([]byte(passwordHash))
	stamp := hex.EncodeToString(sum[:12])
	return signer.Sign("POST", "/reset", url.Values{"user": {userID}, "stamp": {stamp}}, time.Now().Add(30*time.Minute))
}
```

`bites new -auth` writes this whole flow into a new application, the stamp compared under a row lock so two uses at once change the password once ([New application](./new-application.md#signing-in)). A confirmation link names the address it confirms and does nothing when it is already confirmed. A link that does something on GET (an unsubscribe) is followed by scanners: let it open a page whose button is a signed POST. Single use kept by the framework is not provided: it needs a store every instance shares, and the application's own table of tokens does it better.

## Sealed values

**What the application must keep secret or tamper-evident, outside a session, is a value you seal with a [`Sealer`](../reference/security.md#sealer).** A token in a URL that names an invitation, an OAuth refresh token or an API secret stored in a column, a cookie of your own: each is one string that shows nothing and cannot be changed. Make one `Sealer` for each use, from keys of 32 random bytes kept outside the source, and a purpose that says what the value is for. The purpose is required, and a value sealed for one purpose does not open as another, so an invitation token cannot be replayed as an email-change token.

<!-- compiles: decls -->
```go
// Invite is what an invitation link holds: the team it joins and the address it was sent to.
type Invite struct {
	TeamID int64  `json:"team_id"`
	Email  string `json:"email"`
}

// invites is made once, at start: it refuses a missing or short key and an empty purpose then.
func newInvites(key []byte) *bites.Sealer[Invite] {
	return bites.NewSealer[Invite]("team-invite", key)
}

// inviteLink is the text to put in a mail: good for a week.
func inviteLink(invites *bites.Sealer[Invite], teamID int64, email string) (string, error) {
	return invites.Seal(Invite{TeamID: teamID, Email: email}, time.Now().Add(7*24*time.Hour))
}

type acceptIn struct {
	Query struct{ Token string }
}

// accept returns the error as it is: a value that does not open is a 403 and an expired one a 410,
// both problem+json that name nothing secret.
func accept(invites *bites.Sealer[Invite]) func(context.Context, acceptIn) (string, error) {
	return func(ctx context.Context, in acceptIn) (string, error) {
		invite, err := invites.Open(ctx, in.Query.Token)
		if err != nil {
			return "", err
		}
		return invite.Email, nil
	}
}
```

- **Sealed is secret and signed at once.** The value is AES-256-GCM over its JSON and its expiry, written as base64url, so it is safe in a URL, a cookie, a form field and a text column. A holder cannot read it or change a byte of it. There is no signed-but-readable form: a link whose parts the client must see is a [signed URL](#signed-links), which is the one way to sign.
- **The type is the contract.** `Sealer[T]` seals the JSON of a `T` and `Open` gives a `T` back; a value that no longer decodes as `T` (the type changed since it was sealed) is invalid, and the error says so in the log. For a plain string, use `Sealer[string]`.
- **The expiry is the second argument, and zero means never.** Give a link or a cookie a time, as `time.Now().Add(time.Hour)`. The zero `time.Time` is for a value kept in a column until you replace it, a refresh token for example: it never expires, and nothing else limits it. `Open` reads the expiry on the app's clock, so a test moves it with `bitetest.Clock`.
- **Two errors, told apart with `errors.Is`.** `ErrSealInvalid` is a value that is not good: changed, sealed for another purpose, too long, made with a key you no longer have. `ErrSealExpired` is a good value that ran out, and is returned only after it opened, so a forged value is never told it expired. Returned from a handler as they are, they are a 403 and a 410 problem+json that name no key, no purpose and no value. The text of the error, for your log, says which of the reasons it was; a message about a key you do not have is the sign that a key was dropped too soon.
- **Rotate keys as you do for sessions.** `bites.NewSealer[Invite]("team-invite", newKey, oldKey)` seals with `newKey` and still opens what `oldKey` sealed: the value carries the id of its key, so opening tries one key and not each. Drop `oldKey` once the last value it sealed has expired. For a value with no expiry, read each row, open it and seal it again before the key goes, since a dropped key makes its values invalid for good.
- **One purpose, one `Sealer`, one name.** The same keys may serve several `Sealer`s, because the key each value is sealed with is derived from the key and the purpose, but two uses that share a purpose and a type open each other's values. Name the purpose after the use (`"email-change"`, `"oauth-refresh-token"`), and use a key of its own where you can, not the one for `NewSessions` or `NewSigner`: those keys open nothing a `Sealer` made, and the other way round, but one key for one job is what stays right.
- **A sealed value is a bearer token, not a revocable one.** Whoever holds the string may present it until it expires, as often as they like. A value that must work once or be revoked one at a time is a row in a table, and what you seal is its id. A value is at most `SealMaxLen` (64 KiB) of JSON, and a cookie holds far less (4 KiB): seal an id, not a document.
- **Sealing is not hashing.** A password is hashed with [`password`](../reference/password.md), which cannot be reversed. A refresh token you must send to another service again is sealed, because you need the value back.

## Putting it together

The order, outermost first: the request id, CORS, the security headers, the limit by address, CSRF on the cookie-authenticated routes; then the Providers, where the user is authenticated and limited, and the group's [policy](./policies.md).

<!-- compiles: body -->
```go
var accounts Accounts
auth := &Auth{accounts: accounts}
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute})
perUser := limit.NewRate(limit.RateOptions{Name: "user", Limit: 60, Period: time.Minute})
app.Use(bites.RequestID(), bites.SecurityHeaders(), perIP)
api := app.Group("/api", bites.ErrorStatuses(429))
api.Provide(limitedUsers(auth, perUser))
api.Policy(func(context.Context, bites.Request, struct{ User User }) error { return nil }) // signed in
api.Get("/me", profile)
```

## Testing them

Every piece runs over `bitetest`'s in-memory connections. `bitetest.Request.Remote` sets the client's address, so a test of a trusted proxy or of a limit by address picks it; the app's clock is the limiter's and the session's, so a test moves [`bitetest.Clock`](../reference/bitetest.md#bitetestclock) to refill a bucket or expire a session instead of waiting ([testing](./testing.md)).

**A test gets a token from [`jwttest.Token`](../reference/jwt.md#jwttesttoken).** It signs HS256 with a secret the test also gives the app's verifier, so a test of a route behind `BearerAuth` writes no signer of its own. An app that verifies RS256 tokens from an identity provider in production is given an HS256 key in its tests; what is tested is the route, not the provider's keys.

```go
secret := []byte("a test secret of at least 32 bytes")
tok := jwttest.Token(t, secret, "k1", map[string]any{"sub": "ada", "exp": time.Now().Add(time.Hour).Unix()})
req := bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {"Bearer " + tok}}}
_ = req
```
