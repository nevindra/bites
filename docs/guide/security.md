# Security

**Secure an app with security headers, Bearer, Basic and API key authentication through Providers, `Secret` and `Key` values, rate limits, sealed-cookie sessions, CSRF protection, signed links and sealed values.**

**Reference:** [Security](../reference/security.md), [`jwt`](../reference/jwt.md), [`password`](../reference/password.md) · **Design:** [Security](../design/security.md)

Each piece is a constructor that refuses a configuration that cannot work when your program starts. Each refusal of a request is a problem+json answer like every other error ([errors](./errors.md)).

None of them costs the typed request an allocation. A route with a `Session` pays for its cookie.

The examples share these types:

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

Rate limiting by address, HSTS and the access log need the client's real address and scheme. Behind a balancer, name it with [`Options.TrustedProxies`](../reference/app.md#trustedproxies), or every client has the balancer's address. See [deploying](./deploying.md#behind-a-load-balancer).

With no proxy named, nothing a client sends can change its address.

## Serving only your own hosts

An app answers whatever `Host` a request carries unless it lists its own. List them in `Options.Hosts`, and a request for another host is a **421** before any middleware runs.

That refuses two attacks:

- A DNS rebinding page: a site whose name was made to resolve to your server.
- A `Host` chosen to poison a password-reset link.

Build such a link from your configured public URL all the same. The list is the second wall.

With `Options.Hosts` empty, start-up logs a warning. If a reverse proxy in front of the app validates `Host` before forwarding, set [`Options.TrustProxyHost`](../reference/app.md#options) to `true` to acknowledge it and silence the warning. `New` refuses `TrustProxyHost` beside a non-empty `Hosts` list, and routes behind `SignedURL` still require `Options.Hosts`.

For how to list the names, the pod network a metrics scraper calls and `localhost` for `kubectl port-forward`, see [deploying](./deploying.md#serving-only-your-own-hosts).

## Security headers on every answer

[`SecurityHeaders`](../reference/security.md#middlewaresecurityheaders) with no options is right for a JSON API.

<!-- compiles: body -->
```go
app.Use(middleware.RequestID(), middleware.SecurityHeaders())
```

It adds these headers:

- A `Content-Security-Policy` that lets nothing load and forbids framing.
- `X-Frame-Options: DENY`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: no-referrer`
- `Permissions-Policy: geolocation=(), camera=(), microphone=()`
- `Cross-Origin-Resource-Policy: same-site`
- `Strict-Transport-Security` for a year, when the request came over HTTPS.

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

### Pages that serve HTML

Give them their own policy on their own Router. A header your handler sets is kept: `SecurityHeaders` adds only the headers the answer lacks, and two of them in one chain send each header once, the nearer one's.

The frame policy is the CSP's `frame-ancestors`, and `X-Frame-Options` follows it. A policy without `frame-ancestors` is refused, since it would leave the pages frameable.

<!-- compiles: body -->
```go
pages := app.Public().Group("/app")
pages.Use(middleware.SecurityHeaders(middleware.SecurityHeadersOptions{
	CSP:            "default-src 'self'; frame-ancestors 'self'",
	ReferrerPolicy: "strict-origin-when-cross-origin",
}))
```

### Cross-origin headers

`Cross-Origin-Opener-Policy` and `Cross-Origin-Embedder-Policy` are **off** until you ask. They change what a page may open or load:

- `same-origin` cuts the reference to an OAuth or payment popup.
- `require-corp` blocks every cross-origin image or script that does not send `Cross-Origin-Resource-Policy: cross-origin`.

A page Router has these choices:

- Needs cross-origin isolation (`SharedArrayBuffer`): ask for `same-origin` with `credentialless` or `require-corp`.
- Wants to keep popups: `same-origin-allow-popups` keeps them and does not isolate.
- Is a video call or a map: turn the `Permissions-Policy` it needs on, or `NoPermissionsPolicy` off.

The default `Cross-Origin-Resource-Policy: same-site` stops another site from loading your answers as an image or script. It does not touch a `fetch` under CORS. Give `cross-origin` for an avatar or widget script other sites embed.

<!-- compiles: body -->
```go
isolated := app.Public().Group("/studio")
isolated.Use(middleware.SecurityHeaders(middleware.SecurityHeadersOptions{
	CSP:                       "default-src 'self'; frame-ancestors 'self'",
	CrossOriginOpenerPolicy:   "same-origin",
	CrossOriginEmbedderPolicy: "credentialless",
	PermissionsPolicy:         "camera=(self), microphone=(self), geolocation=()",
}))
```

## Authentication

Authenticating says who is calling. A [policy](./policies.md) says who may call each route.

Every route states a policy, or `Public()`, or it does not start. A policy asks for the type your Provider makes. A caller with no credential gets the Provider's 401. One who is not allowed by the policy gets a 403.

### Bearer token

A Provider that asks for a [`bites.BearerCredential`](../reference/providers.md#bearercredential) is given the token of `Authorization: Bearer ...`. The framework reads the credential. Your Provider decides whether it is good.

The framework has already answered a request with no token (a 401 with the challenge) and one with a malformed header (a 400).

The Provider is best a method of the service that owns the accounts, given as a method value as a handler is. A route whose Input has a `User` field and no Provider covering it is refused at Registration. See [providers](./providers.md).

<!-- compiles: decls -->
```go
// Auth decides whether a credential is good; its methods are the application's Providers.
type Auth struct {
	accounts Accounts
}

func (a *Auth) UserOfToken(ctx context.Context, token bites.BearerCredential) (User, error) {
	sum := sha256.Sum256([]byte(token))
	u, ok, err := a.accounts.ByTokenHash(ctx, hex.EncodeToString(sum[:]))
	switch {
	case err != nil:
		return User{}, err // the store failed: a 500, and the client keeps its token
	case !ok:
		return User{}, bites.Unauthorized("the token is not valid") // a 401 with error="invalid_token"
	}
	return u, nil
}
```

<!-- compiles: body -->
```go
var accounts Accounts // your database
auth := &Auth{accounts: accounts}
app.Provide(auth.UserOfToken)
app.Public().Get("/me", profile)
```

What a client gets:

```http
GET /me HTTP/1.1

HTTP/1.1 401 Unauthorized
WWW-Authenticate: Bearer realm="api"
Content-Type: application/problem+json

{"title":"Unauthorized","status":401,"detail":"a Bearer token is required","code":"unauthorized"}
```

How the Provider's error becomes an answer:

- **A 401 your Provider returns** gets the challenge with `error="invalid_token"`, which an OAuth client reads as "refresh the token".
- **A status error** is the answer as it is. Return `bites.Forbidden("...")` for a token without the scope.
- **Any other error** is a 500: your Provider could not decide. A 401 there would tell every client its token is wrong whenever the database is down.
- **A malformed header** is a 400: the `Bearer` scheme with no token or with characters a token cannot hold, or two `Authorization` headers.
- **A request with no Bearer credential at all** is the 401 above.
- The token is never logged and never written in an answer.
- **The realm** is `bites.Options{AuthRealm: "orders"}`, or the title of your API document when you give none, or `api`.

### Basic auth and API keys

Basic auth asks for a [`bites.BasicCredential`](../reference/providers.md#basiccredential), whose `User` and `Password` are decoded.

An API key asks for a field [`bites.APIKeyCredential`](../reference/providers.md#apikeycredential) tagged with the header or the cookie it is sent in:

<!-- compiles: decls -->
```go
func (a *Auth) UserOfPassword(ctx context.Context, c bites.BasicCredential) (User, error) {
	u, ok, err := a.accounts.ByPassword(ctx, c.User, c.Password) // compare hashes in constant time
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, bites.Unauthorized("the credentials are not valid")
	}
	return u, nil
}

func (a *Auth) UserOfKey(ctx context.Context, d struct {
	Key bites.APIKeyCredential `header:"X-API-Key"`
}) (User, error) {
	sum := sha256.Sum256([]byte(d.Key))
	u, ok, err := a.accounts.ByTokenHash(ctx, hex.EncodeToString(sum[:]))
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, bites.Unauthorized("the key is not valid")
	}
	return u, nil
}
```

Look keys and tokens up by a hash of them, so what you store is not a secret and nothing compares a secret byte by byte.

Serve Basic auth only over HTTPS: it sends the password with every request.

### One key or token for one caller

A secret shared with one caller, a job runner or a partner, is a policy of its own.

<!-- compiles: decls -->
```go
type Settings struct {
	APIKey bites.Secret // read from the environment; it prints as [secret]
}

func (a *Auth) Routes(app *bites.App, s Settings) {
	keyed := app.Require(bites.APIKey("X-API-Key", s.APIKey))
	keyed.Get("/jobs", func(ctx context.Context, in struct{}) ([]string, error) { return nil, nil })
}
```

[`bites.APIKey(header, key)`](../reference/policies.md#apikey) and [`bites.BearerToken(token)`](../reference/policies.md#bearertoken) take a [`Secret`](../reference/security.md#secret). They compare in constant time, answer 401 with the challenge and state the scheme in the API document. No Provider and no `User` are involved.

Both panic for a secret no request could match, such as one ending in the newline of a secret file.

An empty `Secret` is refused when the policy is made: an unset setting would be a key anyone can send.

### Accepting a token or an API key

[`bites.AnyOf`](../reference/policies.md#anyof) is one route with several ways in. Give it the policies. The first whose credential the request carries decides:

<!-- compiles: body -->
```go
auth := &Auth{}
app.Provide(auth.UserOfToken)
either := app.Require(bites.AnyOf(bites.Authenticated[User](), bites.APIKey("X-API-Key", bites.NewSecret("partner-key"))))
either.Get("/orders", func(ctx context.Context, in struct{}) ([]string, error) { return nil, nil })
```

- **An absent credential passes to the next.** A request with no Bearer token is not refused by `Authenticated[User]()`. Its 401 wraps `bites.ErrNoCredential`, which `AnyOf` reads as "try the next".
- **A credential that is not good is its own answer.** An expired token is a 401 with `error="invalid_token"` even when a good key is also sent. The next policy is not tried.
- **A request with none** is a 401 whose `WWW-Authenticate` names each scheme, once a line.

### A route for signed-in and anonymous callers

Ask for `bites.Opt[User]` instead of `User`. The route then runs the `User` Provider. The field is absent when the Provider answers that the request carries no credential:

<!-- compiles: decls -->
```go
type Article struct {
	ID     int64 `path:"id"`
	Reader bites.Opt[User]
}

func article(ctx context.Context, in Article) (bites.Text, error) {
	if u, ok := in.Reader.Get(); ok {
		return bites.Text{Body: "the article, with " + u.Name + "'s notes"}, nil
	}
	return bites.Text{Body: "the article"}, nil
}
```

A credential that is sent and not good is still a 401, never an anonymous request. A client with an expired token learns to refresh it.

The rule is the error. A Provider's error that wraps [`bites.ErrNoCredential`](../reference/security.md#errnocredential) is "absent". Every other error is the answer. The credential types answer so when the request carries none. A Provider of yours that reads a cookie says it the same way:

<!-- compiles: decls -->
```go
func (a *Auth) UserOfCookie(ctx context.Context, req bites.Request) (User, error) {
	sid, ok := req.Cookie("sid")
	if !ok {
		return User{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	}
	_ = sid // find the session
	return User{}, bites.Unauthorized("the session has ended")
}
```

Suppose a proxy in front of the app (oauth2-proxy, IAP, Cloudflare Access) adds its own `Authorization: Bearer` that was never the app's. Your Provider says which tokens are its own:

- For a token that is not its own, it returns an error that wraps `ErrNoCredential`. The optional field is absent and the next policy is tried.
- For one that is its own and is not good, it returns a 401.

A Provider that is the only way in answers it as a 401 anyway.

### Verifying a JWT

The core parses no token. The [`jwt` package](../reference/jwt.md) is a verifier whose `Verify` method your Provider of the user calls with the token:

<!-- compiles: body -->
```go
import "github.com/nevindra/bites/jwt"

type Claims struct {
	Subject string     `json:"sub"`
	Scope   jwt.Scopes `json:"scope"` // reads "a b" and ["a","b"]
}

v := jwt.New[Claims](jwt.Config{
	Keys:      jwt.JWKS("https://id.example.com/.well-known/jwks.json", jwt.JWKSOptions{}),
	Issuers:   []string{"https://id.example.com"},
	Audiences: []string{"orders-api"},
})
app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Claims, error) {
	return v.Verify(ctx, string(tok))
})
```

- **The key decides the algorithm.** A key is made with `jwt.HS256`, `jwt.RS256` or `jwt.ES256`. A token whose header names another algorithm, `none` included, is refused before its signature is read.
- **Keys rotate by `kid`.** `jwt.Keys(old, new)` holds a fixed set, and a token must name its key when there are several. `jwt.JWKS` fetches your identity provider's set on the first token, again after an hour, and when a token names a key it lacks, at most once a minute whatever clients send. A fetch that brings no usable key keeps the old set.
- **The claims.** `exp` is required. `exp`, `nbf` and `iat` are checked on the app's clock with 30 seconds of leeway (`Leeway`). `aud` is always checked: `Audiences` is required, and the token's `aud` must hold one of them. `iss` is checked when `Issuers` is not empty: give it whenever the key set is shared with other services. A key private to your app may set `AnyAudience: true` instead of `Audiences`. The payload is then decoded into your type.
- **Name every claim.** A claim fills the field whose `json` tag spells it exactly, so `SUB` does not fill `json:"sub"`. `jwt.New` panics for an exported field with no name in its tag; write `json:"-"` for one no claim fills.
- **Scopes.** Give the claim the type `jwt.Scopes` and a Policy asks `c.Scope.Has("orders:write")`, whether the provider sends `scope` as a string or `scp` as an array. Roles in a nested object (Keycloak's `realm_access.roles`) are a field of your own type. The package verifies tokens and does not issue them. A browser's sign-in is a session.
- **The answers.** A bad, expired or foreign token is a 401 with `error="invalid_token"`. Its detail says which check failed (`the token has expired`, `the signature is not valid`, `the issuer is not the expected one`), and never the token or what was expected. A key set endpoint that is down is a 500, logged, and clients keep their tokens. Return the error `Verify` gave, as in the snippet: it already is the 401.
- **No token.** A request with no Bearer header is the framework's own 401 and never reaches your Provider. For a token you read from somewhere else (a cookie) and find empty, `v.Verify(ctx, "")` is `jwt.ErrNoToken`. That is an absent credential that `AnyOf` passes to the next policy. A token that is there and not good stops at once.
- **The client for the key set** is any [`httpclient.Doer`](../reference/httpclient.md#httpclientdoer). `JWKSOptions{Client: c}` takes an `httpclient` `*Client` (retries of a fetch that was not sent, a cap on the document, the trace) or an `*http.Client`.

The `jwt` package uses the standard library's crypto and, for `JWKS`, `net/http`. It imports `httpclient` for the `Doer` its key-set client is.

It is part of the core module, so `go get github.com/nevindra/bites` brings it.

### The code of a 401

Every 401 the framework makes carries `"code":"unauthorized"`: a missing credential, an `APIKey` or `BearerToken` that does not match, a session that ended mid-request, and a 401 your credential Provider returns with no code of its own.

```http
HTTP/1.1 401 Unauthorized
WWW-Authenticate: Bearer realm="api"
Content-Type: application/problem+json

{"title":"Unauthorized","status":401,"detail":"a Bearer token is required","code":"unauthorized"}
```

- **Missing and bad share the code.** The `detail` and the `WWW-Authenticate` challenge (`error="invalid_token"`) tell them apart.
- **A code you give stays.** `bites.Unauthorized("revoked").WithCode("token_revoked")` is sent as written.
- **A 401 of a route's own handler** has no code until you give one.

Keep asking for [`BearerCredential`](../reference/providers.md#bearercredential) rather than reading `Authorization` yourself: a Provider that reads the header with `req.Header` states no security scheme in the API document.

### What the API document says about it

The [OpenAPI document](./openapi.md) reads the security of each route from what the route runs:

| Route | Document |
|---|---|
| Input asks for a `User` whose Provider asks for a `BearerCredential` | `security: [{"bearerAuth": []}]` and a 401 |
| `BasicCredential` | `basicAuth` |
| `APIKeyCredential` | an `apiKeyAuth` scheme naming its header or its cookie |
| `APIKey` and `BearerToken` | state their own |
| `AnyOf` | each policy's credential as an alternative: `[{"bearerAuth": []}, {"apiKeyAuth": []}]` |
| an `Opt` field | adds the empty alternative: `[{"bearerAuth": []}, {}]` |
| behind a `limit.Rate` | a 429 |
| behind `CSRF` | a 403 on its POST, PUT, PATCH and DELETE |

A Provider that reads a credential with `req.Header(...)` states nothing. Ask for the credential type, and the document knows.

A table with an entry for every route, refused at start when one is missing, is [`UseEach`](../reference/middleware.md#useeach). An audit row keyed on the operation ID, with an exempt list and the final status, is written once and built for each route. A route without an entry stops the program instead of being served without it. That includes the API document and the metrics page, which the function sees marked `Builtin`.

See [Default-deny: a middleware built for each route](./middleware.md#default-deny-a-middleware-built-for-each-route).

### Secrets and keys that cannot be printed

A token, an API key or a database URL held in a [`bites.Secret`](../reference/security.md#secret) prints as `[secret]` under every `fmt` verb, in a `slog` attribute and in JSON. A struct of settings can be logged, and an error that mentions one leaks nothing.

`string(s)` does not compile. The one way out is `s.Reveal()`, a call a reviewer and a search can find.

The 32 random bytes of a signer, a sealer or the sessions are a [`bites.Key`](../reference/security.md#key). Write it in the environment as 64 hexadecimal characters or base64 (`openssl rand -hex 32`). Read it with [`bites.ParseKey`](../reference/security.md#parsekey), or with `config.Load` into a `Key` field. A wrong length or all zeros is refused where the setting is read, not when the first link is signed.

## Storing passwords

The [`password` module](../reference/password.md) hashes with argon2id and checks in constant time. It has three methods of a `Hasher` and no options.

The Input bounds the field with a type of yours. A password too long for the module is a 400 naming the field and never reaches it:

<!-- compiles-with(hash): var in struct{ Body struct{ Email, Password string } }; var user struct{ PasswordHash string } -->
<!-- compiles: body(hash) -->
```go
import "github.com/nevindra/bites/modules/auth/password"

var passwords password.Hasher // one for the program: it holds the bound on memory

type Secret string

type SignUp struct {
	Body struct {
		Email    string `json:"email"`
		Password Secret `json:"password" validate:"min=8,max=1024"` // 1024 is password.MaxLen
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

For an e-mail that has no account, pass `""` as the stored hash. A lookup that finds nothing gives you the zero value. The check takes as long as for a real account, is never OK, and you answer the same 401.

- **A wrong password is `Result{}` and a nil error.** An error is always about the stored hash (`ErrMalformed`, `ErrUnsupported`), the input (`ErrTooLong`, `ErrEmpty`) or the context.
- **The hash carries its parameters** (`$argon2id$v=19$m=65536,t=3,p=1$salt$key`), so keep it whole in one text column.
- **Parameters rise without a migration.** When a release raises them, `Check` hands back a `NewHash` for the old rows at the user's next sign-in, and one `UPDATE` stores it.
- **Imported users** (bcrypt, say) are read through `Hasher.Legacy`, a function that returns a `password.Verifier` for the hashes it knows. They get a `NewHash` at their first sign-in too.
- **Each hash takes about 70 ms and 64 MiB.** A `Hasher` runs at most **4** at once, or `GOMAXPROCS` when lower. The bound is the `Hasher`'s, so make one for the program: two `Hasher`s run 8. A flood of sign-ins is a queue, not an out-of-memory. When **64** calls (16 a slot) already wait, the next gets `password.ErrBusy`. The `auth` module answers it 503 with `Retry-After: 1`. Map it the same way when you call the `Hasher` yourself.
- **Pass the request's context.** A client that leaves stops waiting.
- **Put a [rate limit](#limiting-requests) under the sign-in route**, per account as well as per address.
- **Do not skip the check for an account that does not exist.** An answer that is faster for an unknown e-mail tells an attacker who is registered. When the lookup finds no user, call `passwords.Check(ctx, password, "")`: it takes as long as a `Check` against a real hash, never reports OK, and you answer the same 401.
- **The password is its bytes.** It is not trimmed or Unicode-normalised.
- **A stored hash that asks for more than 128 MiB, 8 passes or 16 lanes is refused**, since the column may have been written by someone else.

## Signing in with the auth module

The [`auth` module](../reference/auth.md) is a sign-in as one call, so the handler is the call and the session it opens.

`Attempt` does all of this:

- Takes one try from a strict limit per email and client address, then one from a looser limit per email.
- Finds the account.
- Checks the password. An email with no account is checked against a decoy hash, so the answer does not come sooner.
- Answers the same 401 for a wrong password, an unknown email and an account with no password.
- Stores a stronger hash when the stored one is weak.

Its doc comment lists each of those choices and a test holds each, so a handler that calls it has not left one out.

It owns no table and no session. You give it two functions that read and write your accounts.

<!-- compiles-with: type Account struct { ID int64; Email, PasswordHash string }; func (Account) User() User { return User{} }; type Handlers struct { accounts *auth.Accounts[Account]; db *pg.Pool } -->
<!-- compiles-with: var accountByEmail *pg.Query[Account]; var upgradeHash *pg.Statement; var accountRows *pg.Table[Account]; var db *pg.Pool; var limits limit.Store -->
<!-- compiles: decls -->
```go
import (
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/auth"
)

var accounts = auth.New(auth.Options[Account]{
	Find: func(ctx context.Context, email auth.Email) (Account, string, error) {
		a, err := accountByEmail.One(ctx, db, string(email)) // pg.ErrNotFound is a 404: no such account
		return a, a.PasswordHash, err
	},
	SetHash: func(ctx context.Context, a Account, oldHash, newHash string) error {
		// UPDATE users SET password_hash = $3 WHERE id = $1 AND password_hash = $2
		_, err := upgradeHash.Exec(ctx, db, a.ID, oldHash, newHash)
		return err
	},
	PerClient: limit.NewRate(limit.RateOptions{Name: "login-client", Limit: 5, Period: time.Minute, Store: limits, OnStoreError: limit.FailClosed}),
	PerEmail:  limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 50, Period: time.Minute, Store: limits, OnStoreError: limit.FailClosed}),
})

type Credentials struct {
	Email    auth.Email // trimmed, lower-cased and checked as it is decoded
	Password string     `validate:"min=12,max=128"` // 128 is under password.MaxLen
}

func (h *Handlers) SignUp(ctx context.Context, in struct{ Body Credentials }) (bites.Created[User], error) {
	hash, err := h.accounts.Hash(ctx, in.Body.Password) // store this, never the password
	if err != nil {
		return bites.Created[User]{}, err
	}
	acct, err := accountRows.Insert(ctx, h.db, Account{Email: string(in.Body.Email), PasswordHash: hash}) // a taken email is a 409
	if err != nil {
		return bites.Created[User]{}, err
	}
	return bites.Created[User]{Body: acct.User(), Location: "/me"}, nil
}

func (h *Handlers) LogIn(ctx context.Context, in struct {
	Request bites.Request
	Session session.Session[Login]
	Body    Credentials
}) (User, error) {
	acct, err := h.accounts.Attempt(ctx, in.Request.ClientAddr(), in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err // a 401 (auth.ErrInvalidCredentials) or a 429 with Retry-After
	}
	in.Session.Set(Login{UserID: acct.ID}) // a new session id: the answer carries its cookie
	return acct.User(), nil
}
```

- **`SetHash` writes only over `oldHash`**, the hash `Find` returned. A password reset during the sign-in then wins.
- **Give the route `bites.ErrorStatuses(401, 429)`**, since the API document cannot see inside the handler.
- **`Attempt` takes the address from the handler,** because only the request has it. Every request with no address (the zero `netip.Addr`) is the client `unknown`, so those requests share the tries of each email.
- **`PerClient` is keyed on email and address.** A guesser is stopped at its own address, so it cannot lock the owner out from another. An IPv6 address counts as its `/64`. Its limit is **5 tries a minute** here.
- **`PerEmail` is the looser cap behind it**, keyed on the email alone: **50 tries a minute** here. It bounds guesses spread over many addresses. Every attempt counts against it, the owner's too, so a botnet that spends the 50 still locks the owner out until the minute ends.
- **A guesser is also slowed by address across accounts.** Put a `limit.Rate` keyed by the client address on the route as well, as [Limiting requests](#limiting-requests) shows. `bites new -auth` writes one, **20 a minute**.
- **Give both a shared store** (`pg/ratelimit` or `redis/ratelimit`) when the application runs more than one instance, or each instance counts its own.
- **A store that fails is a 500, not an open door.** When the limit's store cannot be reached the sign-in is refused.
- **A stored hash that cannot be read is a 500 that names the cause**, not a wrong password. A damaged row is for the application to see.
- **A failure to store a stronger hash is a logged warning and the sign-in succeeds**, since the password was right. The hash is tried again at the next sign-in.

## Limiting requests

A [`limit.Rate`](../reference/limit.md#limitrate) gives each client a bucket: `Limit` requests a `Period` on average, `Burst` at once.

It is a middleware itself. It keys by the client's address, an IPv6 client by its /64. On the app it also counts 404s, so a client scanning paths is limited too.

<!-- compiles: body -->
```go
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute, Burst: 100})
app.Use(perIP)
```

Every allowed answer says what is left. The request over the limit is a 429 that goes no further:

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

### Customising the over-limit response

Set `OnLimit` in [`RateOptions`](../reference/limit.md#limitrateoptions) to return a custom error when a request passes the limit, such as a 404 on a token-lookup route so clients cannot probe whether a token exists:

<!-- compiles: body -->
```go
tokenLimit := limit.NewRate(limit.RateOptions{
	Name:    "tokens",
	Limit:   10,
	Period:  time.Minute,
	OnLimit: func(bites.Request) error { return bites.NotFound("not found") },
})
app.Public().Get("/tokens/{tok}", func(context.Context, struct {
	Tok string `path:"tok"`
}) (bites.Text, error) {
	return bites.Text{Body: "ok"}, nil
}, bites.Use(tokenLimit), bites.ErrorStatuses(404))
```

- When `OnLimit` is nil (the default), `Serve` answers **429** with `Retry-After`, `RateLimit-Policy` and `RateLimit`.
- When `OnLimit` returns a non-nil error, `Serve` answers that error without rate-limit headers, and `Describe` omits 429 from the API document.
- When `OnLimit` returns nil, `Serve` falls back to the default **429** so an over-limit request is never let through.

### A limit per user

Give the Router a policy that calls [`Allow`](../reference/limit.md#limitrateallow) with the user's id. A policy runs after the user's Provider, so the user is known, and only the routes under that Router are limited:

<!-- compiles: decls -->
```go
func limitedPerUser(perUser *limit.Rate) bites.Policy {
	return bites.Allow(func(ctx context.Context, u User) error {
		return perUser.Allow(ctx, strconv.FormatInt(u.ID, 10))
	})
}
```

Give the routes [`ErrorStatuses(429)`](../reference/openapi.md#errorstatuses) so the API document lists the 429. Do not call `Allow` inside the user's Provider: every route that asks for the user is then limited, and the 429 is in none of their documents.

### A limit per client tier

A `limit.Rate` has one `Limit`, so each tier needs a limiter of its own. The key is still the user's id, and the tier picks the limiter:

<!-- compiles: decls -->
```go
func limitedByTier(tiers map[string]*limit.Rate, tierOf func(User) string) bites.Policy {
	return bites.Allow(func(ctx context.Context, u User) error {
		return tiers[tierOf(u)].Allow(ctx, strconv.FormatInt(u.ID, 10))
	})
}
```

A per-key bucket comes from [`Allow`](../reference/limit.md#limitrateallow)`(ctx, key)`, or from `RateOptions.Key` for the middleware. A tier missing from the map is a nil limiter, so fill the map for every tier `tierOf` can return.

### A limit by a key in the body

The handler is the only code that reads the body, so this limit goes there. A sign-in limited per email calls `Allow` with the email it decoded and returns its error, which is the same 429:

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

The API document lists the 429 of a limiter given with `Use` by itself. It cannot see a call inside a Provider or a handler. Give the routes that ask for the user [`ErrorStatuses(429)`](../reference/openapi.md#errorstatuses), and their 429 is documented as the rate limit's answer, with `Retry-After` and `RateLimit`. The group in the example below does.

### Several instances

The in-memory store holds at most `MaxKeys` keys (**100,000** by default), so a client that rotates keys cannot grow it. When full, it drops the keys closest to a full bucket first.

A key costs about 50 B for a client address and at most **80 B** for any other. A long key, such as an email from the body, is kept as a hash. The default is at most about **8 MB**.

Several instances of the app each count on their own. With the in-memory store, N instances allow N times the limit. A sign-in, an emailed code or an invitation limit is a security control that should hold for the application.

Give the limiter a shared [`limit.Store`](../reference/limit.md#limitstore) to share its buckets.

One store serves every limiter. Each `limit.Rate` gives the store its `Name` with every take, so one email limited for sign-in and for invitations is two buckets.

Two limiters of one `Name` that the app is given are refused at Registration, naming both places. A limiter used only through `Allow` runs inside a handler, which Registration cannot see, so give it a `Name` no other limiter has.

With Postgres, use the module [`pg/ratelimit`](../reference/pgratelimit.md). It is one table, with the key kept only as a hash. A request it allows costs one round trip, and one it refuses two.

<!-- compiles-with: var cfg struct{ DatabaseURL bites.Secret } -->
<!-- compiles: body -->
```go
import pgratelimit "github.com/nevindra/bites/modules/pg/ratelimit"

db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := pgratelimit.New(db)
app.Manage(db, store) // the pool makes the table at start; the store deletes the rows of buckets that have been full for a while
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
invites := limit.NewRate(limit.RateOptions{Name: "invite", Limit: 20, Period: time.Hour, Store: store, OnStoreError: limit.FailClosed})
```

The store is a Component that brings its own table. `app.Manage(db, store)` has the pool apply it at start and refuses to start on a table behind it. See [Migrating the database](./migrations.md).

- Keep the cheap in-memory limit by address first (`app.Use` with a limiter that has no `Store`), so a flood is stopped before it reaches the database. Use the shared store for the limits that must hold across instances.
- The time a bucket is measured on is the app's clock. Keep the instances' clocks within a second of each other (NTP): a skew of `s` moves a limit by `s` of bucket.
- The table is `UNLOGGED`, so a crash or failover of Postgres resets every limit once.
- `OnStoreError` is required with a `Store`: `limit.FailClosed` answers every request the limit covers with a 500 while the database is down, `limit.FailOpen` lets them through and logs a Warn on each. Pick `FailClosed` for a sign-in limit and `FailOpen` for one that only smooths load.

With Redis or Valkey, use the module [`redis/ratelimit`](../reference/redisratelimit.md). It takes the application's `redis.UniversalClient` and needs no table and no sweep, because Redis deletes a bucket when its TTL ends. A limit is one Lua script and one round trip, with the key kept only as a hash. One store serves every limiter as above.

Give it to `app.Manage`, and an unreachable Redis stops the start instead of failing the first limited request.

<!-- compiles: body -->
```go
import redisratelimit "github.com/nevindra/bites/modules/redis/ratelimit"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
store := redisratelimit.New(client)
app.Manage(store) // a Redis that does not answer PING stops the start
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
```

Give the server `maxmemory-policy noeviction` (or room). A Redis that evicts buckets resets limits, and one that restarts without persistence resets them once.

Set `ContextTimeoutEnabled: true` on the client, for every Redis store. Without it, a deadline does not end a call, and the store's `Check` logs that at Warn.

## Keeping a session

A [`Session`](../reference/security.md#sessionsession) is a value of your type kept for a browser in a cookie sealed with AES-256-GCM.

Call [`NewSessions`](../reference/security.md#sessionnewsessions) with the app and your keys. An Input field of type `Session[T]` then holds the session. A field of type `T` holds its value for a request that has one.

<!-- compiles: decls -->
```go
type Cart struct {
	Items []string `json:"items"`
}

type AddItem struct {
	Cart session.Session[Cart]
	Body struct{ Item string }
}

func addItem(_ context.Context, in AddItem) (Cart, error) {
	cart, _ := in.Cart.Get()
	cart.Items = append(cart.Items, in.Body.Item)
	in.Cart.Set(cart)
	return cart, nil
}
```

<!-- compiles: body -->
```go
var keys []bites.Key // 32 random bytes each, read from your secret store with bites.ParseKey
session.NewSessions[Cart](app, session.SessionOptions{Keys: keys})
app.Public().Post("/cart", addItem)
```

To change the session, call [`Set`](../reference/security.md#sessionsessionset) or [`Clear`](../reference/security.md#sessionsessionclear) on it. The framework saves the change and sends the cookie after your handler returns. There is no cookie to put in the answer and none to forget.

The answer is still your return value. The session is the one thing a handler changes outside it, and it states it by calling `Set`.

- A handler that returns an error (a status of 400 or more) saves nothing. A sign-in that fails does not sign anyone in, and a sign-out that fails leaves the user signed in.
- A request with no cookie, a forged one or an expired one is a new session (`IsNew()` true, `Get` false), never an error.

```http
HTTP/1.1 200 OK
Set-Cookie: __Host-session=5Xq...; Path=/; Max-Age=86400; HttpOnly; Secure; SameSite=Lax
```

- **A cross-site session needs CSRF.** With `SameSite: bites.NoSameSite`, `Check` refuses a route that changes state and reads the session unless `CSRF` is on the app or the route.
- **The cookie is safe by default**: `HttpOnly`, `Secure`, `SameSite=Lax`, and the `__Host-` prefix. A browser accepts that prefix only from this host over HTTPS, so a sibling subdomain cannot plant one. Browsers treat `localhost` as secure, so development over plain HTTP works.
- **The session lives `MaxAge`** (**24 hours**) from its last `Set`. The expiry is sealed inside, so a cookie kept longer does not keep the session. To make it slide, see [a sliding session](#a-sliding-session).
- **Keys rotate in two deploys.** An instance not yet updated refuses what an updated one seals with a key it lacks.
  1. Add the new key after the old one, and deploy.
  2. Move the new key first, and deploy.
  3. Drop the old key once the longest session has expired.
- **The session is JSON.** `NewSessions` refuses a type that would not read back what it writes, such as an unexported field, an interface or `omitempty` on a pointer, and names the field. A session saved before a deploy changed the type is no session, and a Warn says where.
- **A cookie holds 4096 bytes.** A `Set` that would make a bigger cookie is a 500 that names the sessions and logs the cause, rather than a cookie the browser would drop. Keep less, or give a [`SessionStore`](../reference/security.md#sessionsessionstore). A store that fails to save or delete is the same 500, and nothing is sent.
- **`Set` is the call at sign-in as well as every other change.** It gives the session a new id each time and deletes the old one, so an id planted before the sign-in cannot follow the session up.
- **At sign-out call `Clear`.** With a store, `Set` moves the session to a new id and `Clear` deletes it at once. Without one, a cookie copied before `Clear` still opens until it expires, so a session that must be revocable needs a store.
- **`Get` shows what you did.** After a `Set` it answers the new value, after a `Clear` it answers false, in the same request. `IsNew` answers for the request as it came.
- **Call them inside the handler.** A `Set` or `Clear` after the handler has returned (from a goroutine it started) saves nothing, and is logged at Warn when the answer succeeded.
- **A WebSocket upgrade cannot carry a cookie.** Its answer is a 101, so a change there is not saved, the session keeps opening, and it is logged.
- **A veto after `next` drops the `Set`.** A middleware may turn a successful answer into an error after your handler has returned. The new cookie is then not sent, the old session keeps working, and a Warn is logged.

### Asking for the signed-in user

A route that needs a signed-in user asks for the session's `T`. A request whose session holds none is a 401 that wraps `ErrNoCredential`, so [`Opt[T]`](../reference/providers.md) and `AnyOf` treat it as absent.

The API document states the session cookie, by the name in `SessionOptions.Cookie`, as the credential of every route that asks for `T`, directly or through another Provider or a policy. A route that asks for `Session[T]` alone (a sign-in) needs none.

<!-- compiles: decls -->
```go
type Login struct {
	UserID int64 `json:"user_id"`
}

func userFromSession(_ context.Context, login Login) (User, error) {
	return User{ID: login.UserID}, nil
}
```

A Provider that reads the session cookie by hand, from a `Request`, states no scheme in the API document, so the routes that ask for its value look public there. The Providers `NewSessions` registers state the cookie.

### Ending every session of one user

State the owner and give a store.

1. Give the session type a `SessionOwner` method on the value receiver.
2. Give a [`Store`](../reference/security.md#sessionsessionstore): `Save` records the owner, `DeleteOwner` forgets every session of one.
3. Call [`RevokeOwner`](../reference/security.md#sessionsessionsrevokeowner). It ends them all and returns how many.

<!-- compiles: decls -->
```go
func (l Login) SessionOwner() string { return strconv.FormatInt(l.UserID, 10) }

func revoke(ctx context.Context, logins *session.Sessions[Login], userID int64) (int, error) {
	return logins.RevokeOwner(ctx, strconv.FormatInt(userID, 10))
}
```

`NewSessions` refuses a type that states an owner with no store, since a cookie sealed with no store cannot be revoked. Every `SessionStore` keeps owners, so the revocation never silently reaches nothing.

Disable the user in your own database first, and make the `User` Provider refuse a disabled user on every request. A sign-in that runs beside the revocation can still make a session, and the Provider is what refuses it.

A password change needs the same care, since the sign-in may have checked the old password:

- Keep a counter on the account, and put it in the session at sign-in, read with the password hash.
- Add one in the statement that writes the new password.
- Refuse a session of another count where the Provider loads the user.

`bites new -auth` writes this ([New application](./new-application.md)).

A user's open WebSockets are closed by the same call when the sessions are given the `SocketOwners` as `SessionOptions.Sockets` ([WebSockets](./websockets.md#closing-every-socket-of-one-user)).

**Warning, event streams stay open:** `RevokeOwner` ends no Server-Sent Events stream, so a [`Topics.Events`](../reference/realtime.md#realtimetopicsevents) route of a private key keeps sending to a user you signed out. End it with a context of your own ([Streaming](./streaming.md#ending-a-stream-at-sign-out)).

To sign out everywhere else, for a password change, call [`RevokeOthers`](../reference/security.md#sessionsessionrevokeothers) on the session in hand. It ends every other session of the same user now and keeps this one, so the browser needs no new cookie and the handler returns none.

<!-- compiles: decls -->
```go
func signOutElsewhere(ctx context.Context, login session.Session[Login]) (int, error) {
	return login.RevokeOthers(ctx) // n other sessions ended; this one stays
}
```

Do not end all and save again: between the two the browser's id is gone and its next request is a 401.

- Call it inside the handler, before or after a `Set`. A later call is an error.
- After a `Set`, the sessions of the owner the `Set` names end, and the session it makes is the only one left.
- A `RevokeOwner` that runs before the handler returns still makes that `Set` a **401**.

### Session stores

With Postgres, the store is the module [`pg/session`](../reference/pgsession.md). It is a `session.SessionStore` over the application's `*pg.Pool` that keeps only the SHA-256 of each id. It is a Component: `app.Manage(db, store)` has the pool make its table at start and the store delete expired rows while the app serves.

<!-- compiles-with: var keys []bites.Key -->
<!-- compiles: body -->
```go
import pgsession "github.com/nevindra/bites/modules/pg/session"

db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := pgsession.New(db)
app.Manage(db, store)
session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

With Redis or Valkey, the store is the module [`redis/session`](../reference/redissession.md). It is a `session.SessionStore` over the application's `redis.UniversalClient` that keeps only the SHA-256 of each id and of each owner. It gives each session a TTL, so Redis deletes it when it ends and nothing is created or swept.

Give the store to `Manage`, or `Check` refuses the app. A Redis that does not answer then stops the start.

<!-- compiles: body -->
```go
import redissession "github.com/nevindra/bites/modules/redis/session"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
store := redissession.New(client)
app.Manage(store)
session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

Sessions are revoked at once, as with Postgres, so do not read them from replicas. A request in flight on any instance cannot renew a session that is being revoked. Give the server `maxmemory-policy noeviction` (or room): a Redis that evicts signs users out, and one that evicts a revocation's own record can sign them back in.

The application's own transaction cannot include a Redis write, so the atomic password change below is the Postgres store's.

### Ending sessions in a transaction

A password change that must end the sessions atomically runs `DeleteOwner` in the application's transaction. Run it on `store.On(tx)`, a store bound to the transaction as a value. The sessions end when the transaction commits and not before, so a rollback leaves them alive.

The transaction must be `READ COMMITTED`, Postgres's default, or `DeleteOwner` returns an error. A `Set` of the same owner waits until the transaction ends.

A call on `store` itself runs on the pool, so forgetting the binding is a call you can see.

Pass the caller's own id as `keep`, from `Session.StoreID`, so every other session ends and this one stays. Then `Set` the session once more: the framework saves it with a new id after the handler returns, and the old id goes with it:

<!-- compiles-with(rotate): var pool *pg.Pool; var store *pgsession.Store; var in struct{ S session.Session[Login] } -->
<!-- compiles: body(rotate) returns (bites.NoContent, error) -->
```go
login, _ := in.S.Get()
err := pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
	// UPDATE users SET password_hash = $1 WHERE id = $2, run on tx
	_, err := store.On(tx).DeleteOwner(ctx, login.SessionOwner(), in.S.StoreID())
	return err
})
if err != nil {
	return bites.NoContent{}, err
}
in.S.Set(login) // the caller keeps the session, with a new id
return bites.NoContent{}, nil
```

An empty `keep` ends every session of the owner, this one too, and a `Set` after it is a **401**: the session ended while the request ran, so the `Set` is not kept. Use an empty `keep` where the caller is not signed in, as in a password reset.

### A sliding session

A session lives `MaxAge` from its last `Set`, so one that is only read ends `MaxAge` after login however busy the user is.

Set `RefreshAfter`, and the framework moves the expiry of a session saved longer ago than that, after the handler returns. `MaxAge/2` is the usual value:

<!-- compiles: body -->
```go
session.NewSessions[Cart](app, session.SessionOptions{
	Keys:         keys,
	MaxAge:       24 * time.Hour,
	RefreshAfter: 12 * time.Hour, // a session in use lives 24 hours from its last use
})
```

- The new cookie is added to the answer only when its status is under 400 and the handler did not `Set` or `Clear` the session. So a `Set` or `Clear` of yours wins, and a logout stays a logout.
- With a store, the row keeps its id and gets the new expiry through `SessionStore.Touch`, which creates nothing. A session that was revoked or replaced while the request was in flight stays gone and gets no new cookie.
- Two answers can still cross on the network. A refreshed cookie that arrives after a later `Set` or `Clear` replaces it, and with a store that signs the browser out.
- A WebSocket handshake is not refreshed.
- To hang a row off the browser's session (a push subscription that ends with the cookie session), key it on a hash of `Session.StoreID()`.
- A refresh that fails is logged at Warn and the request goes on.
- `NewSessions` refuses a value that is negative or not under `MaxAge`. Zero (the default) never refreshes.
- A `Set` from a session loaded from a store is kept only if its id still exists. A `RevokeOwner` that ran first makes the `Set` a 401, so it cannot bring the session back. Keep the `User` Provider refusing a disabled user on every request anyway.
- The store checks the old id in the save itself, with [`SessionStore.Renew`](../reference/security.md#sessionsessionstore): a `Set` from a loaded session is two store calls.

Set `MaxLifetime` to end a sliding session at a fixed time after sign-in:

<!-- compiles: body -->
```go
session.NewSessions[Cart](app, session.SessionOptions{
	Keys:         keys,
	MaxAge:       24 * time.Hour,
	RefreshAfter: 12 * time.Hour,
	MaxLifetime:  7 * 24 * time.Hour, // however much it is used, a session ends 7 days after its Set
})
```

- A slide never moves the start. A `Set` starts it again, so `Set` at sign-in and not on every request.
- It is read only with `RefreshAfter`. Zero is **30 days**, or `MaxAge` when that is longer.
- `NewSessions` refuses a value under `MaxAge`, and one without `RefreshAfter`.

An answer that carries a session cookie, or was made for an open session, is sent `Cache-Control: private, no-store`, unless your handler set a `Cache-Control`.

Every answer of a route that asks for the session is sent `Vary: Cookie`, signed in or not.

An app may register more than one `NewSessions` when each uses a distinct session type `T` and a distinct resolved cookie name via `SessionOptions.Cookie`. Each keeps its own keys, store, TTL and OpenAPI cookie scheme, and a single route can read and update both. Calling `NewSessions` twice with the same type or the same resolved cookie name is refused at its line.

A type that is not a type of your own (`string`, an unnamed struct) is refused too, since every untagged Input field of that type would ask for the session.

## Refusing cross-site forgeries

A route a browser authenticates with a cookie needs [`CSRF`](../reference/security.md#middlewarecsrf). Without it, another site's page can make the browser send a request with your user's cookie. List the origins your pages are served from, your own included:

<!-- compiles: body -->
```go
app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}))
```

An app with forms and WebSockets lists its pages once. `CSRFOptions.Origins` left empty reads the origins of [`Options.Origins`](../reference/websocket.md#optionsorigins), the same list the app's WebSocket routes use. Adding a page's origin admits its forms and its sockets together, and the two cannot drift apart:

<!-- compiles: decls -->
```go
func oneList() *bites.App {
	app := bites.New(bites.Options{Origins: []string{"https://app.example.com", "https://admin.example.com"}})
	app.Use(middleware.CSRF(middleware.CSRFOptions{})) // reads the app's list
	return app
}
```

- `CSRF` with no origins on an app with no list, or with `Options.AnyOrigin`, panics where it is given to the app.
- A list given to `CSRF` is its own and is not compared with the app's.
- `AllowOrigins` on a socket route or group narrows the app's list and must be within it.
- [`CORS`](./first-party-middleware.md) never takes the app's list. It lets another origin read answers, which is a different trust, so its `Origins` stay explicit.

What `CSRF` lets through and refuses:

- `GET`, `HEAD`, `OPTIONS` and `TRACE` pass. Keep them free of state changes.
- A request with no cookie and no Basic credentials passes. A Bearer-token client behind the same app is untouched.
- **The exception is a sign-in form posted from another site.** A form's body (urlencoded, multipart or `text/plain`), or no `Content-Type`, with no `Authorization`, from an origin the browser says is not listed, is a 403 even with no cookie. A page elsewhere could sign the browser in to the attacker's account (login CSRF). Put `CSRF` on the sign-in route too. Nothing more is needed.
- A browser says where a request came from in `Sec-Fetch-Site` and `Origin`, which no page can forge. Same-origin passes, a listed origin passes, any other site is a 403.
- A client that sends neither header (an old browser, a script with a cookie jar) must send the `__Host-csrf` cookie's value back in `X-CSRF-Token`. The middleware gives the cookie on the first safe request whose answer no cache may keep. The cookie is readable by your page's script for that purpose:

```js
fetch("/transfer", {
  method: "POST",
  headers: { "X-CSRF-Token": document.cookie.match(/__Host-csrf=([^;]+)/)[1] },
  body: JSON.stringify({ amount: 10 }),
})
```

**Cached answers:** an answer with `public`, `immutable`, or a `max-age` above 0 carries no token cookie, a `Static` file included. A page that gives the token has no `Cache-Control`, or says `private`.

A plain HTML form, with no script, passes by the browser's own headers. The token is read only from the `X-CSRF-Token` header, never from a form field, and a form cannot set a header. It needs none, because every current browser sends `Origin` on a form's POST, and `Sec-Fetch-Site` as well.

The `bitetest` Client sends `Sec-Fetch-Site: same-origin` as a page's own fetch does, so a test of a form route behind `CSRF` is met as a browser's form is. A test of the refusal removes it or sends another site's, and gets the 403 `the request has no Origin, and its CSRF token is missing or does not match`:

<!-- compiles: decls -->
```go
func postEventForm(c *bitetest.Client, session string) *bitetest.Response {
	return c.WithHeader("Cookie", "__Host-session="+session).PostForm("/events", bitetest.Form{"name": "Gala"})
}

func postEventFormFromAnotherSite(c *bitetest.Client, session string) *bitetest.Response {
	return c.WithHeader("Sec-Fetch-Site", "cross-site").WithHeader("Cookie", "__Host-session="+session).PostForm("/events", bitetest.Form{"name": "Gala"}).Expect(403)
}
```

Put `CORS` before `CSRF`, so that a refused request still carries the CORS headers and your page can read the 403.

## Signed links

A link that must not be forged, or kept past its time, is a URL you sign with a [`Signer`](../reference/security.md#sealsigner). A route checks it with the policy [`SignedURL`](../reference/policies.md#sealsignedurl).

Use it for a download, an address confirmation, an unsubscribe or a password reset you deliver yourself. bites sends no mail, so it makes the link and you send it.

Make the `Signer` once from a [`Key`](../reference/security.md#key) kept outside the source, and give it to the route's Router. The check runs before the Input is decoded, so an unsigned URL learns nothing about the route.

<!-- compiles: decls -->
```go
type fileIn struct {
	ID   int64  `path:"id"`
	Name string `query:"name"`
}

func serveFile(ctx context.Context, in fileIn) (string, error) { return in.Name, nil }

func fileApp(key bites.Key) (*bites.App, *seal.Signer, bites.Route[fileIn]) {
	signer := seal.NewSigner(key)
	app := bites.New()
	// The signature is the check: whoever holds a link signer made may follow it, so the route
	// states no other policy.
	file := app.Require(seal.SignedURL(signer)).Get("/files/{id}", serveFile)
	return app, signer, file
}

// fileLink is the link to put in a mail: good for 15 minutes. The Route the route method returned
// says the method, the path and the query that are signed.
func fileLink(signer *seal.Signer, file bites.Route[fileIn], id int64, name string) (string, error) {
	return signer.SignURL(file, fileIn{ID: id, Name: name}, time.Now().Add(15*time.Minute))
}
```

`SignURL` takes the `Route` that the route method returned ([routing](./routing.md#linking-to-a-route)). The signed method, path and query are the route's own. It is refused when the route is not behind `SignedURL` or is behind another `Signer`.

`SignURL` returns `/files/7?expires=1767225600&name=a.pdf&signature=...`, the query sorted by key.

- The expiry is required. It is the moment the link stops, as a `time.Time`. There is no link that lasts for ever and no default.
- A request whose URL is changed in any way (another id, another value, an added parameter, another method, a later expiry) is a **403**.
- So is one with a good signature past its expiry. Its message says when it expired, so your page can offer a new link.
- The 403 does not say which part was wrong.
- A URL with no signature at all is a **401**.

The expiry is read on the app's clock, so a test moves it:

<!-- compiles: decls -->
```go
func linkExpires(t *testing.T) {
	clk := bitetest.NewClock()
	signer := seal.NewSigner(bites.Key{7})
	app := bites.New(bites.Options{Clock: clk})
	file := app.Require(seal.SignedURL(signer)).Get("/files/{id}", serveFile)
	c := bitetest.New(t, app)

	u, _ := signer.SignURL(file, fileIn{ID: 7, Name: "a.pdf"}, clk.Now().Add(time.Hour))
	c.Get(u).Expect(200) // a fresh link
	clk.Advance(time.Hour)
	c.Get(u).Expect(403) // an expired link
}
```

- **The method, the path and the query are signed.** A link signed for `GET` also opens a HEAD request and no other method. A one-click unsubscribe (a POST route) is signed for `POST` by its own route.
  - The path is the one your app routes, percent-encoded as the client will send it, and the query is as `url.Values.Encode` writes it. A mail client or proxy that re-encodes the URL breaks the signature, so test the link through the path it will take.
- **The host is not signed, and `Options.Hosts` must be set.** `Check` refuses a route behind `SignedURL` on an app that lists no hosts. Behind a proxy, sign the path the app routes and give the result to [`Request.PublicURL`](../reference/middleware.md#requestpublicurl), which adds the scheme, the host and the proxy's prefix. In a mail sent by a worker with no request, write the public address of the site yourself in front of the signed path.
- **`expires` and `signature` are the framework's query parameters.** A `query` field or a Provider that reads either is refused when the route is registered, and an unknown-key check lets them through. The API document lists them as required and states the 401 and the 403.
- **A link or a token on one route is [`AnyOf`](../reference/policies.md#anyof).** Write `app.Require(bites.AnyOf(seal.SignedURL(signer), bites.BearerToken(token)))`. A valid link opens the route with no token. A bad link is a 403 and never falls back to the token. With neither, the answer is a 401. The route's plain `Route.URL` is the unsigned path there, and `SignURL` makes the link.
- **Rotate keys as you do for sessions**, in two deploys: `seal.NewSigner(oldKey, newKey)` first, then `seal.NewSigner(newKey, oldKey)`. The first key signs and both verify. Drop `oldKey` once the last link it signed has expired. Dropping a key voids every link it signed, which is how you revoke all of them.
- **Use a key of its own for links**, not the one for `NewSessions`.
- **Keep the lifetime short.** There is no longest lifetime, and nothing makes a long one safe. A link is a bearer token, used by whoever holds it, a mail scanner and a proxy's log included. Use minutes for a reset or a confirmation, hours for a download.
- **Send `Referrer-Policy: no-referrer` on the page the link opens**, so the link is not passed on to another site. `SecurityHeaders` does it by default.

### A link used once

A signed link is not used once. Until it expires, anyone who holds the URL can use it as often as they like. A mail scanner often follows a link before the person does.

A link that must work once is tied to state that its use changes. Put in its signed query a value that your handler compares with the value now, and the change the link makes kills it.

<!-- compiles: decls -->
```go
// resetLink signs a stamp of the password hash into the link, so the link dies when the password
// changes: the handler compares the stamp in the link with the stamp of the hash it loads. The
// stamp hashes the whole hash, because every argon2id hash starts with the same characters.
func resetLink(signer *seal.Signer, reset bites.Route[resetIn], userID, passwordHash string) (string, error) {
	sum := sha256.Sum256([]byte(passwordHash))
	stamp := hex.EncodeToString(sum[:12])
	return signer.SignURL(reset, resetIn{User: userID, Stamp: stamp}, time.Now().Add(30*time.Minute))
}

// resetIn is the Input of the POST /reset route that SignedURL guards.
type resetIn struct {
	User  string `query:"user"`
	Stamp string `query:"stamp"`
}
```

`bites new -auth` writes this whole flow into a new application. The stamp is compared under a row lock, so two uses at once change the password once. See [New application](./new-application.md#signing-in).

- A confirmation link names the address it confirms and does nothing when it is already confirmed.
- A link that does something on GET (an unsubscribe) is followed by scanners. Let it open a page whose button is a signed POST.
- Single use kept by the framework is not provided. It needs a store every instance shares, and the application's own table of tokens does it better.

## Sealed values

What the application must keep secret or tamper-evident, outside a session, is a value you seal with a [`Sealer`](../reference/security.md#sealsealer). Examples:

- A token in a URL that names an invitation.
- An OAuth refresh token or an API secret stored in a column.
- A cookie of your own.

Each is one string that shows nothing and cannot be changed.

Make one `Sealer` for each use, from [`Key`s](../reference/security.md#key) kept outside the source, and a purpose that says what the value is for. The purpose is required. A value sealed for one purpose does not open as another, so an invitation token cannot be replayed as an email-change token.

<!-- compiles: decls -->
```go
// Invite is what an invitation link holds: the team it joins and the address it was sent to.
type Invite struct {
	TeamID int64  `json:"team_id"`
	Email  string `json:"email"`
}

// invites is made once, at start: it refuses a missing or zero key and an empty purpose then.
func newInvites(key bites.Key) *seal.Sealer[Invite] {
	return seal.NewSealer[Invite]("team-invite", key)
}

// inviteLink is the text to put in a mail: good for a week.
func inviteLink(invites *seal.Sealer[Invite], teamID int64, email string) (string, error) {
	return invites.Seal(Invite{TeamID: teamID, Email: email}, time.Now().Add(7*24*time.Hour))
}

type acceptIn struct {
	Token string `query:"token"`
}

// accept returns the error as it is: a value that does not open is a 403 and an expired one a 410,
// both problem+json that name nothing secret.
func accept(invites *seal.Sealer[Invite]) func(context.Context, acceptIn) (string, error) {
	return func(ctx context.Context, in acceptIn) (string, error) {
		invite, err := invites.Open(ctx, in.Token)
		if err != nil {
			return "", err
		}
		return invite.Email, nil
	}
}
```

- **Sealed is secret and signed at once.** The value is AES-256-GCM over its JSON and its expiry, written as base64url, so it is safe in a URL, a cookie, a form field and a text column. A holder cannot read it or change a byte of it. There is no signed-but-readable form: a link whose parts the client must see is a [signed URL](#signed-links), which is the one way to sign.
- **The type is the contract.** `Sealer[T]` seals the JSON of a `T`, and `Open` gives a `T` back. A value that no longer decodes as `T` (the type changed since it was sealed) is invalid, and the error says so in the log. For a plain string, use `Sealer[string]`.
- **The expiry is the second argument, and zero means never.** Give a link or a cookie a time, as `time.Now().Add(time.Hour)`. The zero `time.Time` is for a value kept in a column until you replace it, a refresh token for example. It never expires, and nothing else limits it. `Open` reads the expiry on the app's clock, so a test moves it with `bitetest.Clock`.
- **Two errors, told apart with `errors.Is`.** `ErrSealInvalid` is a value that is not good: changed, sealed for another purpose, too long, made with a key you no longer have. `ErrSealExpired` is a good value that ran out. It is returned only after the value opened, so a forged value is never told it expired.
- **Returned from a handler as they are**, they are a 403 and a 410 problem+json that name no key, no purpose and no value. The text of the error, for your log, says which of the reasons it was. A message about a key you do not have is the sign that a key was dropped too soon.
- **Rotate keys as you do for sessions**, in two deploys: `seal.NewSealer[Invite]("team-invite", oldKey, newKey)` first, then `newKey, oldKey`. The first key seals and both open. The value carries the id of its key, so opening tries one key and not each. Drop `oldKey` once the last value it sealed has expired. For a value with no expiry, read each row, open it and seal it again before the key goes, since a dropped key makes its values invalid for good.
- **One purpose, one `Sealer`, one name.** The same keys may serve several `Sealer`s, because the key each value is sealed with is derived from the key and the purpose. But two uses that share a purpose and a type open each other's values. Name the purpose after the use (`"email-change"`, `"oauth-refresh-token"`).
- **Use a key of its own where you can**, not the one for `NewSessions` or `NewSigner`. Those keys open nothing a `Sealer` made, and the other way round, but one key for one job is what stays right.
- **A sealed value is a bearer token, not a revocable one.** Whoever holds the string may present it until it expires, as often as they like. A value that must work once or be revoked one at a time is a row in a table, and what you seal is its id.
- **A value is at most `SealMaxLen` (64 KiB) of JSON**, and a cookie holds far less (4 KiB). Seal an id, not a document.
- **Sealing is not hashing.** A password is hashed with [`password`](../reference/password.md), which cannot be reversed. A refresh token you must send to another service again is sealed, because you need the value back.

## Putting it together

The order, outermost first:

1. The request id, CORS, the security headers, the limit by address.
2. CSRF on the cookie-authenticated routes.
3. The Providers, where the user is authenticated.
4. The group's [policies](./policies.md), where a limit per user is.

<!-- compiles: body -->
```go
var accounts Accounts
auth := &Auth{accounts: accounts}
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute})
perUser := limit.NewRate(limit.RateOptions{Name: "user", Limit: 60, Period: time.Minute})
app.Use(middleware.RequestID(), middleware.SecurityHeaders(), perIP)
app.Provide(auth.UserOfToken)
signedIn := app.Require(bites.Authenticated[User](), limitedPerUser(perUser)).Group("/api")
signedIn.Get("/me", profile, bites.ErrorStatuses(429))
```

## Testing them

Every piece runs over `bitetest`'s in-memory connections.

- `bitetest.Request.Remote` sets the client's address, so a test of a trusted proxy or of a limit by address picks it.
- The app's clock is the limiter's and the session's. A test moves [`bitetest.Clock`](../reference/bitetest.md#bitetestclock) to refill a bucket or expire a session instead of waiting. See [testing](./testing.md).

A test gets a token from [`jwttest.Token`](../reference/jwt.md#jwttesttoken). It signs HS256 with a secret the test also gives the app's verifier, so a test of a route whose Provider asks for a `BearerCredential` writes no signer of its own.

An app that verifies RS256 tokens from an identity provider in production is given an HS256 key in its tests. What is tested is the route, not the provider's keys.

<!-- compiles-with: var t *testing.T -->
<!-- compiles: body -->
```go
secret := []byte("a test secret of at least 32 bytes")
tok := jwttest.Token(t, secret, "k1", map[string]any{"sub": "ada", "exp": time.Now().Add(time.Hour).Unix()})
srv := bitetest.New(t, app) // an app whose verifier holds secret
srv.WithHeader("Authorization", "Bearer "+tok).Get("/me").Expect(200)
```
