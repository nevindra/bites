# Security

**Put security headers on every answer, authenticate with a Bearer token (a JWT through the `jwt` module), Basic auth or an API key through a Provider that asks for the credential, hold what must not be printed in a `Secret` and a `Key`, limit requests per client or per user, keep a `Session` in a sealed cookie, seal what the application keeps secret, and refuse cross-site forgeries.**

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

Rate limiting by address, HSTS and the access log all need the client's real address and scheme. Behind a balancer, name it with [`Options.TrustedProxies`](../reference/app.md#trustedproxies), or every client has the balancer's address ([deploying](./deploying.md#behind-a-load-balancer)). With no proxy named, nothing a client sends can change its address.

## Serving only your own hosts

An app answers whatever `Host` a request carries unless it lists its own: list them in `Options.Hosts`, and a request for another host is a 421 before any middleware runs. That refuses a DNS rebinding page (a site whose name was made to resolve to your server) and a `Host` chosen to poison a password-reset link. Build such a link from your configured public URL all the same; the list is the second wall. How to list the names, the pod network a metrics scraper calls and `localhost` for `kubectl port-forward` is in [deploying](./deploying.md#serving-only-your-own-hosts) ([ADR 0119](../adr/0119-an-app-that-lists-its-hosts-answers-421-to-any-other-before-its-middleware.md)).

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

**Pages that serve HTML get their own policy on their own Router**, because a header your handler sets is invisible to middleware, and a browser that receives two policies enforces both. The frame policy is the CSP's `frame-ancestors`, and `X-Frame-Options` follows it; a policy without `frame-ancestors` is refused, since it would leave the pages frameable.

<!-- compiles: body -->
```go
pages := app.Public().Group("/app")
pages.Use(bites.SecurityHeaders(bites.SecurityHeadersOptions{
	CSP:            "default-src 'self'; frame-ancestors 'self'",
	ReferrerPolicy: "strict-origin-when-cross-origin",
}))
```

**The cross-origin headers that change what a page may open or load are off until you ask.** `Cross-Origin-Opener-Policy` and `Cross-Origin-Embedder-Policy` are not sent by default, because `same-origin` cuts the reference to an OAuth or payment popup and `require-corp` blocks every cross-origin image or script that does not send `Cross-Origin-Resource-Policy: cross-origin`. A page Router that needs cross-origin isolation (`SharedArrayBuffer`) asks for `same-origin` with `credentialless` or `require-corp`; `same-origin-allow-popups` keeps the popups and does not isolate; a page Router that is a video call or a map turns the `Permissions-Policy` it needs on, or `NoPermissionsPolicy` off. The default `Cross-Origin-Resource-Policy: same-site` stops another site from loading your answers as an image or script, and does not touch a `fetch` under CORS; give `cross-origin` for an avatar or widget script other sites embed.

<!-- compiles: body -->
```go
isolated := app.Public().Group("/studio")
isolated.Use(bites.SecurityHeaders(bites.SecurityHeadersOptions{
	CSP:                       "default-src 'self'; frame-ancestors 'self'",
	CrossOriginOpenerPolicy:   "same-origin",
	CrossOriginEmbedderPolicy: "credentialless",
	PermissionsPolicy:         "camera=(self), microphone=(self), geolocation=()",
}))
```

## Authentication

**Authenticating says who is calling; a [policy](./policies.md) says who may call each route.** Every route states one, or `Public()`, or it does not start ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)); a policy asks for the type your Provider makes, so a caller with no credential is the Provider's 401 and one who is not allowed the policy's 403.

**The framework reads the credential; your Provider decides whether it is good.** A Provider that asks for a [`bites.BearerCredential`](../reference/providers.md#bearercredential) is given the token of `Authorization: Bearer ...`, and the framework has already answered a request with none (a 401 with the challenge) and one with a malformed header (a 400). The Provider is best a method of the service that owns the accounts, given as a method value as a handler is ([ADR 0014](../adr/0014-services-are-plain-go-values.md)). A route whose Input has a `User` field and no Provider covering it is refused at Registration ([providers](./providers.md)).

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

{"title":"Unauthorized","status":401,"detail":"a Bearer token is required"}
```

- **A 401 your Provider returns** gets the challenge with `error="invalid_token"`, which an OAuth client reads as "refresh the token".
- **A status error** is the answer as it is: return `bites.Forbidden("...")` for a token without the scope.
- **Any other error** is a 500: your Provider could not decide. A 401 there would tell every client its token is wrong whenever the database is down.
- A malformed header (the `Bearer` scheme with no token or with characters a token cannot hold, or two `Authorization` headers) is a 400; a request with no Bearer credential at all is the 401 above. The token is never logged and never written in an answer.
- **The realm** is `bites.Options{AuthRealm: "orders"}`, or the title of your API document when you give none, or `api`.

**Basic auth** asks for a [`bites.BasicCredential`](../reference/providers.md#basiccredential), whose `User` and `Password` are decoded, and **an API key** for a field [`bites.APIKeyCredential`](../reference/providers.md#apikeycredential) tagged with the header or the cookie it is sent in:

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

Look keys and tokens up by a hash of them, so what you store is not a secret and nothing compares a secret byte by byte. Serve Basic auth only over HTTPS: it sends the password with every request.

### One key or token for one caller

**A secret shared with one caller, a job runner or a partner, is a policy of its own.** [`bites.APIKey(header, key)`](../reference/policies.md#apikey) and [`bites.BearerToken(token)`](../reference/policies.md#bearertoken) take a [`Secret`](../reference/security.md#secret), compare in constant time, answer 401 with the challenge, and state the scheme in the API document. No Provider and no `User` are involved:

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

An empty `Secret` is refused when the policy is made: an unset setting would be a key anyone can send.

### Accepting a token or an API key

**[`bites.AnyOf`](../reference/policies.md#anyof) is one route with several ways in.** Give it the policies; the first whose credential the request carries decides:

<!-- compiles: body -->
```go
auth := &Auth{}
app.Provide(auth.UserOfToken)
either := app.Require(bites.AnyOf(bites.Authenticated[User](), bites.APIKey("X-API-Key", bites.NewSecret("partner-key"))))
either.Get("/orders", func(ctx context.Context, in struct{}) ([]string, error) { return nil, nil })
```

- **An absent credential passes to the next.** A request with no Bearer token is not refused by `Authenticated[User]()`: its 401 wraps `bites.ErrNoCredential`, which `AnyOf` reads as "try the next".
- **A credential that is not good is its own answer.** An expired token is a 401 with `error="invalid_token"` even when a good key is also sent: the next policy is not tried.
- **A request with none** is a 401 whose `WWW-Authenticate` names each scheme, once a line.

### A route for signed-in and anonymous callers

**Ask for `bites.Opt[User]` instead of `User`.** The route then runs the `User` Provider, and the field is absent when the Provider answers that the request carries no credential:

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

A credential that is sent and not good is still a 401, never an anonymous request: a client with an expired token learns to refresh it. The rule is the error: a Provider's error that wraps [`bites.ErrNoCredential`](../reference/security.md#errnocredential) is "absent", and every other error is the answer. The credential types answer so when the request carries none; a Provider of yours that reads a cookie says it the same way:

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

Where a proxy in front of the app (oauth2-proxy, IAP, Cloudflare Access) adds its own `Authorization: Bearer` that was never the app's, your Provider says which tokens are its own: for one that is not, it returns an error that wraps `ErrNoCredential`, so the optional field is absent and the next policy is tried; for one that is its own and is not good, a 401. A Provider that is the only way in answers it as a 401 anyway.

### Verifying a JWT

The core parses no token. The [`jwt` module](../reference/jwt.md) is a verifier whose `Verify` method your Provider of the user calls with the token ([ADR 0062](../adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md)):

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
})
app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Claims, error) {
	return v.Verify(ctx, string(tok))
})
```

- **The key decides the algorithm.** A key is made with `jwt.HS256`, `jwt.RS256` or `jwt.ES256`, and a token whose header names another algorithm, `none` included, is refused before its signature is read.
- **Keys rotate by `kid`.** `jwt.Keys(old, new)` holds a fixed set, and a token must name its key when there are several; `jwt.JWKS` fetches your identity provider's set on the first token, again after an hour, and when a token names a key it lacks, at most once a minute whatever clients send.
- **The claims.** `exp` is required; `exp`, `nbf` and `iat` are checked on the app's clock with 30 seconds of leeway (`Leeway`), and `iss` and `aud` when `Issuers` and `Audiences` are not empty: the token's `iss` must be one of the list and its `aud` must hold one of the other. Give both whenever the key set is shared with other services. The payload is then decoded into your type.
- **Scopes.** Give the claim the type `jwt.Scopes` and a Policy asks `c.Scope.Has("orders:write")`, whether the provider sends `scope` as a string or `scp` as an array. Roles in a nested object (Keycloak's `realm_access.roles`) are a field of your own type. The module verifies tokens and does not issue them; a browser's sign-in is a session.
- **The answers.** A bad, expired or foreign token is a 401 with `error="invalid_token"` whose detail says which check failed (`the token has expired`, `the signature is not valid`, `the issuer is not the expected one`), and never the token or what was expected; a key set endpoint that is down is a 500, logged, and clients keep their tokens. Return the error `Verify` gave, as in the snippet: it already is the 401. A request with no Bearer header is the framework's own 401 and never reaches your Provider; a token you read from somewhere else (a cookie) and find empty is `v.Verify(ctx, "")`, which is `jwt.ErrNoToken`, an absent credential that `AnyOf` passes to the next policy, while a token that is there and not good stops at once.
- **The client for the key set** is any [`httpclient.Doer`](../reference/httpclient.md#httpclientdoer): `JWKSOptions{Client: c}` takes the `httpclient` module's `*Client` (retries of a fetch that was not sent, a cap on the document, the trace) or an `*http.Client`.

The `jwt` module uses the standard library's crypto and, for `JWKS`, `net/http`; it requires the `httpclient` module for the `Doer` its key-set client is (`go get` brings it). Add it with `go get github.com/nevindra/bites/modules/jwt` (until the first release tags the modules, from inside the repository; see [the API documentation UI](./api-docs-ui.md) for the same caveat).

### What the API document says about it

The [OpenAPI document](./openapi.md) reads the security of each route from what the route runs ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)): a route whose Input asks for a `User` whose Provider asks for a `BearerCredential` has `security: [{"bearerAuth": []}]` and a 401, a `BasicCredential` is `basicAuth`, an `APIKeyCredential` an `apiKeyAuth` scheme naming its header or its cookie, and `APIKey` and `BearerToken` state theirs; an `AnyOf` lists each of its policies' credentials as an alternative (`[{"bearerAuth": []}, {"apiKeyAuth": []}]`), an `Opt` field adds the empty one (`[{"bearerAuth": []}, {}]`); a route behind a `limit.Rate` has a 429 and one behind `CSRF` a 403 on its POST, PUT, PATCH and DELETE. A Provider that reads a credential with `req.Header(...)` states nothing: ask for the credential type, and the document knows.

**A permission for every route, refused at start when one is missing, is [`UseEach`](../reference/middleware.md#useeach).** An authorization check keyed on the operation ID, with an exempt list and an audit row of the final status, is written once and built for each route; a route without an entry stops the program instead of being served open, and that includes the API document and the metrics page, which the function sees marked `Builtin`. See [Default-deny: a middleware built for each route](./middleware.md#default-deny-a-middleware-built-for-each-route).

### Secrets and keys that cannot be printed

**A token, an API key or a database URL held in a [`bites.Secret`](../reference/security.md#secret) prints as `[secret]`** under every `fmt` verb, in a `slog` attribute and in JSON, so a struct of settings can be logged and an error that mentions one leaks nothing; `string(s)` does not compile, and the one way out is `s.Reveal()`, a call a reviewer and a search can find. **The 32 random bytes of a signer, a sealer or the sessions are a [`bites.Key`](../reference/security.md#key)**, written in the environment as 64 hexadecimal characters or base64 (`openssl rand -hex 32`) and read by [`bites.ParseKey`](../reference/security.md#parsekey) or by `config.Load` into a `Key` field, which refuses a wrong length or all zeros where the setting is read and not when the first link is signed.

## Storing passwords

The [`password` module](../reference/password.md) hashes with argon2id and checks in constant time, in three methods of a `Hasher` and no options ([ADR 0100](../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md)). The Input bounds the field with a type of yours, so a password too long for the module is a 400 naming the field and never reaches it:

```go
import "github.com/nevindra/bites/modules/password"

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

For an e-mail that has no account, pass `""` as the stored hash (a lookup that finds nothing gives you the zero value): the check takes as long as for a real account, is never OK, and you answer the same 401.

- **A wrong password is `Result{}` and a nil error.** An error is always about the stored hash (`ErrMalformed`, `ErrUnsupported`), the input (`ErrTooLong`, `ErrEmpty`) or the context.
- **The hash carries its parameters** (`$argon2id$v=19$m=65536,t=3,p=1$salt$key`), so keep it whole in one text column. When a release raises the parameters, `Check` hands back a `NewHash` for the old rows at the user's next sign-in and one `UPDATE` stores it; there is no migration. Users imported from another system (bcrypt, say) are read through `Hasher.Legacy`, a function that returns a `password.Verifier` for the hashes it knows, and they get a `NewHash` at their first sign-in too.
- **Each hash takes about 70 ms and 64 MiB**, and a `Hasher` runs at most 4 at once (or `GOMAXPROCS`, when lower; the bound is fixed), so a flood of sign-ins is a queue and not an out-of-memory. Pass the request's context: a client that leaves stops waiting. Put a [rate limit](#limiting-requests) under the sign-in route, per account as well as per address.
- **Do not skip the check for an account that does not exist.** An answer that is faster for an unknown e-mail tells an attacker who is registered. When the lookup finds no user, call `passwords.Check(ctx, password, "")`: it takes as long as a `Check` against a real hash, never reports OK, and you answer the same 401.
- **The password is its bytes.** It is not trimmed or Unicode-normalised, and a stored hash that asks for more than 128 MiB, 8 passes or 16 lanes is refused, since the column may have been written by someone else.

## Signing in with the auth module

The [`auth` module](../reference/auth.md) is a sign-in as one call, so the handler is the call and the session it opens ([ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)). `Attempt` takes one try from a limit per email, finds the account, checks the password (an email with no account against a decoy hash, so the answer does not come sooner), answers the same 401 for a wrong password, an unknown email and an account with no password, and stores a stronger hash when the stored one is weak. Its doc comment lists each of those choices and a test holds each, so a handler that calls it has not left one out. It owns no table and no session: you give it two functions that read and write your accounts.

```go
import (
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/auth"
)

accounts := auth.New(auth.Options[Account]{
	Find: func(ctx context.Context, email auth.Email) (Account, string, error) {
		a, err := accountByEmail.One(ctx, db, string(email)) // pg.ErrNotFound is a 404: no such account
		return a, a.PasswordHash, err
	},
	SetHash: func(ctx context.Context, a Account, hash string) error {
		return setPassword.ExecOne(ctx, db, a.ID, hash)
	},
	PerEmail: limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 5, Period: time.Minute, Store: limits}),
})

type Credentials struct {
	Email    auth.Email                           // trimmed, lower-cased and checked as it is decoded
	Password string `validate:"min=12,max=128"` // 128 is under password.MaxLen
}

func (a *Auth) SignUp(ctx context.Context, in struct{ Body Credentials }) (bites.Created[User], error) {
	hash, err := a.accounts.Hash(ctx, in.Body.Password) // store this, never the password
	if err != nil {
		return bites.Created[User]{}, err
	}
	acct, err := accounts.Insert(ctx, a.db, Account{Email: string(in.Body.Email), PasswordHash: hash}) // a taken email is a 409
	if err != nil {
		return bites.Created[User]{}, err
	}
	return bites.Created[User]{Body: acct.User(), Location: "/me"}, nil
}

func (a *Auth) LogIn(ctx context.Context, in struct {
	Session bites.Session[Login]
	Body    Credentials
}) (User, error) {
	acct, err := a.accounts.Attempt(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err // a 401 (auth.ErrInvalidCredentials) or a 429 with Retry-After
	}
	in.Session.Set(Login{UserID: acct.ID}) // a new session id: the answer carries its cookie
	return acct.User(), nil
}
```

- **Give the route `bites.ErrorStatuses(401, 429)`**, since the API document cannot see inside the handler.
- **The limit by email is not the limit by address.** `Attempt` limits the tries at one account, so a guesser who spreads over many accounts is not slowed by it; put a `limit.Rate` keyed by the client address on the route as well, as [Limiting requests](#limiting-requests) shows. Give `PerEmail` a `pgratelimit` or `redisratelimit` store when the application runs more than one instance, or each instance counts its own five.
- **The limit can be used to lock an account out.** Anyone can spend an address's five tries a minute, so its owner is told to retry after a few seconds for as long as the attacker keeps trying. That is the price of a limit that does not say which emails exist; a limit by address cannot do it, and a lock that lasts longer than the Period would be worse.
- **A store that fails is a 500, not an open door.** When the limit's store cannot be reached the sign-in is refused.
- **A stored hash that cannot be read is a 500 that names the cause**, not a wrong password: a damaged row is for the application to see.
- **A failure to store a stronger hash is a logged warning and the sign-in succeeds**, since the password was right; the hash is tried again at the next sign-in.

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
func (a *Auth) LimitedUser(perUser *limit.Rate) func(context.Context, bites.BearerCredential) (User, error) {
	return func(ctx context.Context, tok bites.BearerCredential) (User, error) {
		u, err := a.UserOfToken(ctx, tok)
		if err != nil {
			return User{}, err
		}
		return u, perUser.Allow(ctx, strconv.FormatInt(u.ID, 10))
	}
}
```

The Provider still asks for the `BearerCredential`, so the API document keeps the Bearer scheme and its 401 for every route that asks for the user, and `perUser.Allow` runs after the token is good.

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
db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := pgratelimit.New(db)
app.Manage(db, store) // the pool makes the table at start; the store deletes the rows of buckets that have been full for a while
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
invites := limit.NewRate(limit.RateOptions{Name: "invite", Limit: 20, Period: time.Hour, Store: store})
```

The store is a Component that brings its own table: `app.Manage(db, store)` has the pool apply it at start and refuses to start on a table behind it ([Migrating the database](./migrations.md)). Keep the cheap in-memory limit by address first (`app.Use` with a limiter that has no `Store`) so a flood is stopped before it reaches the database, and use the shared store for the limits that must hold across instances. The time a bucket is measured on is the app's clock, so keep the instances' clocks within a second of each other (NTP): a skew of `s` moves a limit by `s` of bucket. The table is `UNLOGGED`, so a crash or failover of Postgres resets every limit once. A store's error is a 500: if you would rather let requests through while the database is down, make your store say so.

**With Redis or Valkey, it is the module [`redisratelimit`](../reference/redisratelimit.md)**, which takes the application's `redis.UniversalClient` and needs no table and no sweep, because Redis deletes a bucket when its TTL ends (give it to `app.Manage` and an unreachable Redis stops the start instead of failing the first limited request). A limit is one Lua script and one round trip, the key kept only as a hash, and one store serves every limiter as above:

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := redisratelimit.New(client)
app.Manage(store) // optional: a Redis that does not answer PING stops the start
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
```

Give the server `maxmemory-policy noeviction` (or room): a Redis that evicts buckets resets limits, and one that restarts without persistence resets them once.

## Keeping a session

**A [`Session`](../reference/security.md#session) is a value of your type kept for a browser in a cookie sealed with AES-256-GCM.** Call [`NewSessions`](../reference/security.md#newsessions) once, with the app and your keys; an Input field of type `Session[T]` then holds the session, and a field of type `T` holds its value for a request that has one.

<!-- compiles: decls -->
```go
type Cart struct {
	Items []string `json:"items"`
}

type AddItem struct {
	Cart bites.Session[Cart]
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
bites.NewSessions[Cart](app, bites.SessionOptions{Keys: keys})
app.Public().Post("/cart", addItem)
```

**Changing the session is calling [`Set`](../reference/security.md#sessionset) or [`Clear`](../reference/security.md#sessionclear) on it; the framework saves the change and sends the cookie after your handler returns**, so there is no cookie to put in the answer and none to forget. The answer is still your return value: the session is the one thing a handler changes outside it, and it states it by calling `Set`. A handler that returns an error (a status of 400 or more) saves nothing, so a sign-in that fails does not sign anyone in and a sign-out that fails leaves the user signed in. A request with no cookie, a forged one or an expired one is a new session (`IsNew()` true, `Get` false), never an error.

```http
HTTP/1.1 200 OK
Set-Cookie: __Host-session=5Xq...; Path=/; Max-Age=86400; HttpOnly; Secure; SameSite=Lax
```

- **The cookie is safe by default**: `HttpOnly`, `Secure`, `SameSite=Lax`, and the `__Host-` prefix, which a browser accepts only from this host over HTTPS, so a sibling subdomain cannot plant one. Browsers treat `localhost` as secure, so development over plain HTTP works.
- **The session lives `MaxAge`** (24 hours) from its last `Set`, and the expiry is sealed inside, so a cookie kept longer does not keep the session. To make it slide, see [a sliding session](#a-sliding-session).
- **Keys rotate**: put the new key first, keep the old one after it until the longest session has expired, then drop it.
- **A cookie holds 4096 bytes.** A `Set` that would make a bigger cookie is a 500 that names the sessions and logs the cause, rather than a cookie the browser would drop; keep less, or give a [`SessionStore`](../reference/security.md#sessionstore). A store that fails to save or delete is the same 500, and nothing is sent.
- **`Set` is the call at sign-in as well as every other change**: it gives the session a new id each time and deletes the old one, so an id planted before the sign-in cannot follow the session up, and a sign-in has one call to make. At sign-out call `Clear`. With a store, `Set` moves the session to a new id and `Clear` deletes it at once; without one, a cookie copied before `Clear` still opens until it expires, so a session that must be revocable needs a store.
- **`Get` shows what you did**: after a `Set` it answers the new value, after a `Clear` it answers false, in the same request. `IsNew` answers for the request as it came.
- **Call them inside the handler.** A `Set` or `Clear` after the handler has returned (from a goroutine it started) saves nothing, and is logged at Warn when the answer succeeded. In a WebSocket's upgrade the answer is a 101, which cannot carry a cookie: a change there is not saved, so the session keeps opening, and is logged. A middleware that turns a successful answer into an error after your handler has returned cannot unsave the `Set`: with a store the session has moved to a new id and the browser does not hear of it, so keep such a middleware (a veto after `next`) off the routes that sign users in.

**A route that needs a signed-in user asks for the session's `T`**, and a request whose session holds none is a 401 that wraps `ErrNoCredential`, so [`Opt[T]`](../reference/providers.md) and `AnyOf` treat it as absent. The API document states the session cookie, by the name in `SessionOptions.Cookie`, as the credential of every route that asks for `T`, directly or through another Provider or a policy, and a route that asks for `Session[T]` alone (a sign-in) as needing none:

<!-- compiles: decls -->
```go
type Login struct {
	UserID int64 `json:"user_id"`
}

func userFromSession(_ context.Context, login Login) (User, error) {
	return User{ID: login.UserID}, nil
}
```

A Provider that reads the session cookie by hand, from a `Request`, states no scheme in the API document, so the routes that ask for its value look public there; the Providers `NewSessions` registers state the cookie.

**To end every session of one user, state the owner and use a store that can find it.** Give the session type a `SessionOwner` method on the value receiver, and a [`Store`](../reference/security.md#ownersessionstore) that implements `OwnerSessionStore` (`SaveOwned` records the owner, `DeleteOwner` forgets every session of one). [`RevokeOwner`](../reference/security.md#sessionsrevokeowner) then ends them all and returns how many:

<!-- compiles: decls -->
```go
func (l Login) SessionOwner() string { return strconv.FormatInt(l.UserID, 10) }

func revoke(ctx context.Context, logins *bites.Sessions[Login], userID int64) (int, error) {
	return logins.RevokeOwner(ctx, strconv.FormatInt(userID, 10))
}
```

`NewSessions` refuses a type that states an owner with no store (a cookie sealed with no store cannot be revoked) or with a store that cannot keep owners, so the revocation never silently reaches nothing. Disable the user in your own database first and make the `User` Provider refuse a disabled user on every request: a request that was already running can save its session back after the revocation, and the Provider is what refuses it. A user's open WebSockets are closed by the same handler, with [`SocketOwners`](./websockets.md#closing-every-socket-of-one-user).

**To sign out everywhere else, for a password change, call [`RevokeOthers`](../reference/security.md#sessionrevokeothers) on the session in hand.** It ends every other session of the same user now and keeps this one, so the browser needs no new cookie and the handler returns none. Do not end all and save again: between the two the browser's id is gone and its next request is a 401. Before or after a `Set` in the same handler is the same: the sessions of the owner the `Set` names end, and the session the `Set` makes is the only one left.

<!-- compiles: decls -->
```go
func signOutElsewhere(ctx context.Context, login bites.Session[Login]) (int, error) {
	return login.RevokeOthers(ctx) // n other sessions ended; this one stays
}
```

**With Postgres, the store is the module [`pgsession`](../reference/pgsession.md).** It is an `OwnerSessionStore` over the application's `*pg.Pool` that keeps only the SHA-256 of each id and is a Component: `app.Manage(db, store)` has the pool make its table at start and the store delete expired rows while the app serves:

```go
db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := pgsession.New(db)
app.Manage(db, store)
bites.NewSessions[Login](app, bites.SessionOptions{Keys: keys, Store: store})
```

**With Redis or Valkey, the store is the module [`redissession`](../reference/redissession.md).** It is an `OwnerSessionStore` over the application's `redis.UniversalClient` that keeps only the SHA-256 of each id and of each owner and gives each session a TTL, so Redis deletes it when it ends and nothing is created or swept (`app.Manage(store)` is optional and makes a Redis that does not answer stop the start):

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := redissession.New(client)
app.Manage(store)
bites.NewSessions[Login](app, bites.SessionOptions{Keys: keys, Store: store})
```

Sessions are revoked at once, as with Postgres, so do not read them from replicas, and give the server `maxmemory-policy noeviction` (or room): a Redis that evicts signs users out. The application's own transaction cannot include a Redis write, so the atomic password change below is the Postgres store's.

**A password change that must end the sessions atomically runs `DeleteOwner` in the application's transaction:** run it on `store.On(tx)`, a store bound to the transaction as a value, and the sessions end when the transaction commits and not before, so a rollback leaves them alive. A call on `store` itself runs on the pool, so forgetting the binding is a call you can see. The empty `keep` ends every session of the owner, this one too, so the handler signs the user in again with `Set`, which the framework saves once the handler returns:

```go
login, _ := in.S.Get()
err := pg.Tx(ctx, pool, pg.TxOptions{}, func(tx pg.DB) error {
	// UPDATE users SET password_hash = $1 WHERE id = $2, run on tx
	_, err := store.On(tx).DeleteOwner(ctx, login.SessionOwner(), "")
	return err
})
if err != nil {
	return bites.NoContent{}, err
}
in.S.Set(login) // the caller is signed in again, with a new id
return bites.NoContent{}, nil
```

### A sliding session

A session lives `MaxAge` from its last `Set`, so one that is only read ends `MaxAge` after login however busy the user is. Set `RefreshAfter` and the framework moves the expiry of a session when a request opens one that was saved longer ago than that; `MaxAge/2` is the usual value:

```go
bites.NewSessions[Cart](app, bites.SessionOptions{
	Keys:         keys,
	MaxAge:       24 * time.Hour,
	RefreshAfter: 12 * time.Hour, // a session in use lives 24 hours from its last use
})
```

The new cookie is added to the answer only when its status is under 400 and the handler did not `Set` or `Clear` the session, so a `Set` or `Clear` of yours wins and a logout stays a logout. With a store the row keeps its id and gets the new expiry through `SessionStore.Touch`, which creates nothing: a session that was revoked while the request was in flight (`RevokeOwner`, "sign out everywhere") stays revoked and gets no new cookie. To hang a row off the browser's session (a push subscription that ends with the cookie session), key it on a hash of `Session.StoreID()`. A refresh that fails is logged at Warn and the request goes on. `NewSessions` refuses a value that is negative or not under `MaxAge`; zero (the default) never refreshes. A refresh racing a revocation can put a deleted session back, like a `Set`: keep the `User` Provider refusing a disabled user on every request.

**An app has one `NewSessions`.** An answer carries one session cookie, so a second call is refused at its line, naming the first: keep what both need in one session type. A type that is not a type of your own (`string`, an unnamed struct) is refused too, since every untagged Input field of that type would ask for the session.

## Refusing cross-site forgeries

**A route a browser authenticates with a cookie needs [`CSRF`](../reference/security.md#csrf)**, or another site's page can make the browser send a request with your user's cookie. List the origins your pages are served from, your own included:

<!-- compiles: body -->
```go
app.Use(bites.CSRF(bites.CSRFOptions{Origins: []string{"https://app.example.com"}}))
```

**An app with forms and WebSockets lists its pages once.** `CSRFOptions.Origins` left empty reads the origins of [`Options.WebSocketOrigins`](../reference/websocket.md#optionswebsocketorigins), the same list the app's WebSocket routes use, so adding a page's origin admits its forms and its sockets together and the two cannot drift apart:

<!-- compiles: decls -->
```go
func oneList() *bites.App {
	app := bites.New(bites.Options{WebSocketOrigins: []string{"https://app.example.com", "https://admin.example.com"}})
	app.Use(bites.CSRF(bites.CSRFOptions{})) // reads the app's list
	return app
}
```

`CSRF` with no origins on an app with no list, or with `Options.AnyWebSocketOrigin`, panics where it is given to the app. A list given to `CSRF` is its own and is not compared with the app's; `AllowOrigins` on a socket route or group narrows the app's list and must be within it. [`CORS`](./first-party-middleware.md) never takes the app's list: it lets another origin read answers, which is a different trust, so its `Origins` stay explicit.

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

**A plain HTML form, with no script, passes by the browser's own headers.** The token is read only from the `X-CSRF-Token` header, never from a form field, and a form cannot set a header; it needs none, because every current browser sends `Origin` on a form's POST, and `Sec-Fetch-Site` as well. The `bitetest` Client sends `Sec-Fetch-Site: same-origin` as a page's own fetch does, so a test of a form route behind `CSRF` is met as a browser's form is; a test of the refusal removes it or sends another site's, and gets the 403 `the request has no Origin, and its CSRF token is missing or does not match`:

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

**A link that must not be forged, or kept past its time, is a URL you sign with a [`Signer`](../reference/security.md#signer) and a route checks with the policy [`SignedURL`](../reference/policies.md#signedurl).** A download, an address confirmation, an unsubscribe, a password reset you deliver yourself: bites sends no mail, so it makes the link and you send it. Make the `Signer` once from a [`Key`](../reference/security.md#key) kept outside the source, and give it to the route's Router; the check runs before the Input is decoded, so an unsigned URL learns nothing about the route.

<!-- compiles: decls -->
```go
type fileIn struct {
	ID   int64  `path:"id"`
	Name string `query:"name"`
}

func serveFile(ctx context.Context, in fileIn) (string, error) { return in.Name, nil }

func fileApp(key bites.Key) (*bites.App, *bites.Signer, bites.Route[fileIn]) {
	signer := bites.NewSigner(key)
	app := bites.New()
	// The signature is the check: whoever holds a link signer made may follow it, so the route
	// states no other policy.
	file := app.Require(bites.SignedURL(signer)).Get("/files/{id}", serveFile)
	return app, signer, file
}

// fileLink is the link to put in a mail: good for 15 minutes. The Route the route method returned
// says the method, the path and the query that are signed.
func fileLink(signer *bites.Signer, file bites.Route[fileIn], id int64, name string) (string, error) {
	return signer.SignURL(file, fileIn{ID: id, Name: name}, time.Now().Add(15*time.Minute))
}
```

`SignURL` takes the `Route` that the route method returned ([routing](./routing.md#linking-to-a-route)), so the signed method, path and query are the route's own, and it is refused when the route is not behind `SignedURL` or is behind another `Signer`.

`SignURL` returns `/files/7?name=a.pdf&expires=1767225600&signature=...`. The expiry is required and is the moment the link stops, as a `time.Time`; there is no link that lasts for ever and no default. A request whose URL is changed in any way (another id, another value, an added parameter, another method, a later expiry) is a **403**, and so is one with a good signature past its expiry, whose message says when it expired so your page can offer a new link; a URL with no signature at all is a **401**. The 403 does not say which part was wrong. The expiry is read on the app's clock, so a test moves it:

<!-- compiles: decls -->
```go
func linkExpires(t *testing.T) {
	clk := bitetest.NewClock()
	signer := bites.NewSigner(bites.Key{7})
	app := bites.New(bites.Options{Clock: clk})
	file := app.Require(bites.SignedURL(signer)).Get("/files/{id}", serveFile)
	c := bitetest.New(t, app)

	u, _ := signer.SignURL(file, fileIn{ID: 7, Name: "a.pdf"}, clk.Now().Add(time.Hour))
	c.Get(u).Expect(200) // a fresh link
	clk.Advance(time.Hour)
	c.Get(u).Expect(403) // an expired link
}
```

- **The method, the path and the query are signed.** A link signed for `GET` also opens a HEAD request and no other method; a one-click unsubscribe (a POST route) is signed for `POST` by its own route. The path is the one your app routes, percent-encoded as the client will send it, and the query is as `url.Values.Encode` writes it. A mail client or proxy that re-encodes the URL breaks the signature, so test the link through the path it will take.
- **The host is not signed.** Behind a proxy, sign the path the app routes and give the result to [`Request.PublicURL`](../reference/middleware.md#requestpublicurl), which adds the scheme, the host and the proxy's prefix. In a mail sent by a worker with no request, write the public address of the site yourself in front of the signed path.
- **`expires` and `signature` are the framework's query parameters.** A `query` field or a Provider that reads either is refused when the route is registered, and `RejectUnknownQueryKeys` lets them through. The API document lists them as required and states the 401 and the 403.
- **A link or a token on one route is [`AnyOf`](../reference/policies.md#anyof).** `app.Require(bites.AnyOf(bites.SignedURL(signer), bites.BearerToken(token)))`: a valid link opens the route with no token, a bad link is a 403 and never falls back to the token, and with neither the answer is a 401. The route's plain `Route.URL` is the unsigned path there; `SignURL` makes the link.
- **Rotate keys as you do for sessions.** `bites.NewSigner(newKey, oldKey)` signs with `newKey` and still accepts links made with `oldKey`; drop `oldKey` once the last link it signed has expired. Dropping a key voids every link it signed, which is how you revoke all of them. Use a key of its own for links, not the one for `NewSessions`.
- **Keep the lifetime short.** There is no longest lifetime, and nothing makes a long one safe: a link is a bearer token, used by whoever holds it, a mail scanner and a proxy's log included. Minutes for a reset or a confirmation, hours for a download. The link opens a page that should send `Referrer-Policy: no-referrer`, which `SecurityHeaders` does by default, so it is not passed on to another site.

**A signed link is not used once.** Until it expires, anyone who holds the URL can use it as often as they like, and a mail scanner often follows a link before the person does. A link that must work once is tied to state that its use changes: put in its signed query a value that your handler compares with the value now, and the change the link makes kills it.

<!-- compiles: decls -->
```go
// resetLink signs a stamp of the password hash into the link, so the link dies when the password
// changes: the handler compares the stamp in the link with the stamp of the hash it loads. The
// stamp hashes the whole hash, because every argon2id hash starts with the same characters.
func resetLink(signer *bites.Signer, reset bites.Route[resetIn], userID, passwordHash string) (string, error) {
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

`bites new -auth` writes this whole flow into a new application, the stamp compared under a row lock so two uses at once change the password once ([New application](./new-application.md#signing-in)). A confirmation link names the address it confirms and does nothing when it is already confirmed. A link that does something on GET (an unsubscribe) is followed by scanners: let it open a page whose button is a signed POST. Single use kept by the framework is not provided: it needs a store every instance shares, and the application's own table of tokens does it better.

## Sealed values

**What the application must keep secret or tamper-evident, outside a session, is a value you seal with a [`Sealer`](../reference/security.md#sealer).** A token in a URL that names an invitation, an OAuth refresh token or an API secret stored in a column, a cookie of your own: each is one string that shows nothing and cannot be changed. Make one `Sealer` for each use, from [`Key`s](../reference/security.md#key) kept outside the source, and a purpose that says what the value is for. The purpose is required, and a value sealed for one purpose does not open as another, so an invitation token cannot be replayed as an email-change token.

<!-- compiles: decls -->
```go
// Invite is what an invitation link holds: the team it joins and the address it was sent to.
type Invite struct {
	TeamID int64  `json:"team_id"`
	Email  string `json:"email"`
}

// invites is made once, at start: it refuses a missing or zero key and an empty purpose then.
func newInvites(key bites.Key) *bites.Sealer[Invite] {
	return bites.NewSealer[Invite]("team-invite", key)
}

// inviteLink is the text to put in a mail: good for a week.
func inviteLink(invites *bites.Sealer[Invite], teamID int64, email string) (string, error) {
	return invites.Seal(Invite{TeamID: teamID, Email: email}, time.Now().Add(7*24*time.Hour))
}

type acceptIn struct {
	Token string `query:"token"`
}

// accept returns the error as it is: a value that does not open is a 403 and an expired one a 410,
// both problem+json that name nothing secret.
func accept(invites *bites.Sealer[Invite]) func(context.Context, acceptIn) (string, error) {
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
api := app.Require(bites.Authenticated[User]()).Group("/api") // signed in
api.Provide(auth.LimitedUser(perUser))
api.Get("/me", profile, bites.ErrorStatuses(429))
```

## Testing them

Every piece runs over `bitetest`'s in-memory connections. `bitetest.Request.Remote` sets the client's address, so a test of a trusted proxy or of a limit by address picks it; the app's clock is the limiter's and the session's, so a test moves [`bitetest.Clock`](../reference/bitetest.md#bitetestclock) to refill a bucket or expire a session instead of waiting ([testing](./testing.md)).

**A test gets a token from [`jwttest.Token`](../reference/jwt.md#jwttesttoken).** It signs HS256 with a secret the test also gives the app's verifier, so a test of a route whose Provider asks for a `BearerCredential` writes no signer of its own. An app that verifies RS256 tokens from an identity provider in production is given an HS256 key in its tests; what is tested is the route, not the provider's keys.

```go
secret := []byte("a test secret of at least 32 bytes")
tok := jwttest.Token(t, secret, "k1", map[string]any{"sub": "ada", "exp": time.Now().Add(time.Hour).Unix()})
srv := bitetest.New(t, app) // an app whose verifier holds secret
srv.WithHeader("Authorization", "Bearer "+tok).Get("/me").Expect(200)
```
