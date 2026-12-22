# jwt

**The package that verifies JSON Web Tokens for a Provider that asks for a `bites.BearerCredential`, with the standard library's crypto, where the key fixes the algorithm and a token's header never chooses it.**

**Guide:** [security](../guide/security.md) · **Design:** [security](../design/security.md)

`github.com/nevindra/bites/jwt` is a package of the core module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so an application that does not import it does not link it. Its tests are run with `go test ./jwt/...` from the root. The decision is [ADR 0062](../adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md).

It imports the `bites` package and [`httpclient`](./httpclient.md), for the one interface `httpclient.Doer` that `JWKSOptions.Client` is.

```go
v := jwt.New[Claims](jwt.Config{Keys: jwt.Keys(jwt.HS256("2026-11", secret)), Issuers: []string{"https://id.example.com"}, Audiences: []string{"api"}, Clock: clock})
app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Claims, error) {
	return v.Verify(ctx, string(tok))
})
```

Every failure of the token is one of the `Err` values below, each a `bites.HasStatus` that answers 401 with a message naming the check that failed, so a Provider that returns what `Verify` returned gives the client the challenge with `error="invalid_token"`, except a key source that could not look: that is any other error and a 500. A request with no Bearer token never reaches `Verify`: the framework answers it, a 401 that wraps `bites.ErrNoCredential`; an empty token given to `Verify` is `ErrNoToken`, the same. No error text holds the token or a part of it.

### `jwt.Key`

```go
type Key struct { /* unexported */ }
```

Key is one verification key. Its algorithm is fixed when it is made and never taken from a token. The zero `Key` is not usable.

### `jwt.Key.ID`

```go
func (k Key) ID() string
```

ID is the key's id, the `kid` a token names it by.

### `jwt.Key.Algorithm`

```go
func (k Key) Algorithm() string
```

Algorithm is `"HS256"`, `"RS256"` or `"ES256"`, and `""` for the zero `Key`.

### `jwt.HS256`

```go
func HS256(id string, secret []byte) Key
```

HS256 returns a key that verifies HMAC SHA-256 signatures. The secret is copied. It panics, naming the file and line of the call, for a secret shorter than 32 bytes (RFC 7518 section 3.2).

### `jwt.RS256`

```go
func RS256(id string, pub *rsa.PublicKey) Key
```

RS256 returns a key that verifies RSASSA-PKCS1-v1_5 SHA-256 signatures. It panics for a nil key, for a modulus under 2048 bits and for a public exponent that is even, under 3 or over 2^31-1.

### `jwt.ES256`

```go
func ES256(id string, pub *ecdsa.PublicKey) Key
```

ES256 returns a key that verifies ECDSA P-256 SHA-256 signatures, in the 64 byte `r||s` form of RFC 7518 section 3.4; a DER signature is refused. It panics for a nil key and for a curve other than P-256.

### `jwt.KeySource`

```go
type KeySource interface {
	Key(ctx context.Context, kid string) (Key, error)
}
```

KeySource finds the key a token names by its `kid`, `""` when the header has none. It returns an error wrapping `ErrUnknownKey` for a `kid` it does not have, which is an invalid credential. Any other error means it could not look, is not an invalid credential, and is a 500.

### `jwt.Keys`

```go
func Keys(keys ...Key) KeySource
```

Keys returns a fixed `KeySource`. With one key, a token with no `kid` uses it; with several, a token must name one by `kid`, which is how a secret is rotated. It panics for no key, a zero `Key`, two keys with one id, and several keys when one has an empty id.

### `jwt.Config`

```go
type Config struct {
	Keys      KeySource
	Issuers   []string
	Audiences []string
	AnyAudience bool
	Leeway    time.Duration
	Clock     bites.Clock
	MaxSize   int
}
```

Config configures `New`. `Keys` is required. `Issuers`, when not empty, are the `iss` values accepted: the token's `iss` must equal one of them. `Audiences` are the `aud` values accepted: the token's `aud` (a string or an array) must hold at least one of them. It is required, because a verifier that checks no audience accepts a token the issuer made for another application. `AnyAudience`, when true, accepts any `aud` and is the one way to leave `Audiences` empty: use it only when the key is private to the app. `New` panics for empty `Audiences` without `AnyAudience`, and for both set. Empty `Issuers` checks no issuer: give it whenever the key source is shared. `Leeway` is the clock skew allowed for `exp`, `nbf` and `iat`: 30 seconds when zero, refused when negative or over 5 minutes. `Clock` is the clock `exp`, `nbf` and `iat` are judged on; when nil it is `bites.Now` of `Verify`'s context, the app's clock in a request and the real clock outside one. `MaxSize` is the longest token accepted in bytes, 8192 when zero, refused when negative.

### `jwt.Scopes`

```go
type Scopes []string
```

Scopes is the list of scopes a token grants, read from either form identity providers write it in: a space-separated string (`scope` of RFC 8693 and RFC 9068, Azure's `scp`) or an array of strings (Okta's `scp`). Use it as the type of the claim in the claims type given to `New`, and a Policy asks the question in one line: `c.Scope.Has("orders:write")`. An absent or `null` claim is no scopes; a claim that is a number, an object or an array with a non-string makes `Verify` fail with `ErrMalformed`. Roles kept in a nested object are read by a field of the application's own type: `Scopes` does not look inside objects.

### `jwt.Scopes.UnmarshalJSON`

```go
func (s *Scopes) UnmarshalJSON(b []byte) error
```

UnmarshalJSON reads a space-separated string or an array of strings. It is what makes `Scopes` accept both forms.

### `jwt.Scopes.Has`

```go
func (s Scopes) Has(scope string) bool
```

Has reports whether the token grants `scope`, compared exactly: scopes are case-sensitive.

### `jwt.Scopes.HasAll`

```go
func (s Scopes) HasAll(scopes ...string) bool
```

HasAll reports whether the token grants every one of `scopes`. With none it is true.

### `jwt.Verifier`

```go
type Verifier[C any] struct { /* unexported */ }
```

Verifier verifies tokens and decodes their claims into `C`. It is safe for concurrent use.

`C` is decoded with `encoding/json/v2`: a claim fills the field whose `json` tag spells its name exactly, so `SUB` does not fill `json:"sub"`. Every exported field, at any depth, names its claim in a tag, or says `json:"-"`. An embedded struct needs no tag, since its fields are the claims. A type with an `UnmarshalJSON`, `UnmarshalJSONFrom` or `UnmarshalText` method decodes itself and is not looked into.

### `jwt.New`

```go
func New[C any](cfg Config) *Verifier[C]
```

New returns a `Verifier` of `C`. It panics, with a message starting `jwt.New: ` and ending with the file and line of the call, for a nil `Keys`, a `Leeway` out of range, a negative `MaxSize`, empty `Audiences` without `AnyAudience`, `AnyAudience` with `Audiences`, and these:

| `New` panics for | Why | Change it to |
|---|---|---|
| `""` in `Audiences` or `Issuers` | an unset setting; a token with no `iss` would pass `""` | the real value, or leave `Issuers` nil |
| a field with no name in its `json` tag | it would be read only as the Go name | `json:"claim_name"`, or `json:"-"` |
| `case:ignore` | a claim's name is case-sensitive | the name as the issuer writes it |
| `string` on a field that is not a number | every token with the claim would be a 401 | no `string` option |
| a `time.Duration` | `encoding/json/v2` has no JSON form for it | an `int64` |
| a struct with two fields of one name, or no exported field | every token would be a 401 | tags that differ, or an `UnmarshalJSON` |
| a `bites.Opt` or `bites.Null` | it is read by `encoding/json`'s rules, which fill a field from a claim of another case | a pointer, `nil` when the claim is absent or `null` |

### `jwt.Verifier.Verify`

```go
func (v *Verifier[C]) Verify(ctx context.Context, token string) (C, error)
```

Verify checks the token and decodes its claims into a `C`; call it from a Provider that asks for a `bites.BearerCredential`, with `string(tok)`, and return its error as it is. An empty token is `ErrNoToken`. It checks, in this order: the size, the three strict base64url parts and the header (`crit` is refused), the key the `kid` names, that the header's `alg` is the key's algorithm, the signature, and only then the claims: `exp` is required, then `exp`, `nbf` and `iat` against the clock and the leeway, `iss` and `aud`. Unknown claims are ignored.

Names are case-sensitive and unique (RFC 7519 section 4). The header and the registered claims are read under their exact names, so `EXP` is not `exp`. One name twice in any object of the header or the payload is `ErrMalformed`, and so are two top-level claims whose names differ only in case, such as `sub` and `SUB`. The claims type `C` is decoded by exact name ([`jwt.Verifier`](#jwtverifier)). A JSON array of another length than a Go array field is `ErrMalformed`.

### `jwt.Expiry`

```go
type Expiry struct{ Exp float64 }
```

Expiry is the `exp` claim of a token, for a claims type to embed. `Verify` has checked that it is there and has not passed. A WebSocket is authenticated once, at the handshake, so its handler closes the socket when the token expires: `s.CloseAt(in.Claims.ExpiresAt(), bites.CloseUnauthorized, "token expired")` ([`Socket.CloseAt`](./websocket.md#socketcloseat)). `Exp` is in seconds since the Unix epoch, as the token states it.

### `jwt.Expiry.ExpiresAt`

```go
func (e Expiry) ExpiresAt() time.Time
```

ExpiresAt is the time `exp` names, without the leeway `Verify` allows. It is the zero time when `Exp` is zero or out of range, which `CloseAt` treats as already past.

### `jwt.JWKS`

```go
func JWKS(url string, o JWKSOptions) KeySource
```

JWKS returns a `KeySource` that fetches a JSON Web Key Set (RFC 7517) from `url`, on the first lookup and then when `MaxAge` has passed or when a `kid` is not in the set and the last attempt ended more than `MinRefresh` ago. One fetch serves all concurrent lookups. A set older than `MaxAge` that holds the `kid` is used at once and refreshed once in the background (at most one refresh at a time and none within `MinRefresh` of the last attempt, a failure logged at Warn with the old set kept), so no lookup waits for the endpoint; a `kid` the set lacks still waits for its fetch, which `MinRefresh` rate-limits. A lookup waiting for another's fetch gives up when its context ends, with an error that wraps `ctx.Err()`. The fetch itself does not take the request's cancellation, so a client that leaves does not fail it for the others, and every fetch's request carries a deadline of **10 seconds**, whatever the client. The default client follows a redirect only to https, at most five; an `http` url (the loopback) may also be redirected to `http` on the loopback. A failed fetch keeps the old set; a lookup whose own fetch failed returns that error, which is not an invalid credential. **A document with no usable key, an empty one included, is a failed fetch**: the error names what was skipped, as `3 keys, none usable: kid "k1" is OKP/EdDSA`, the cached set stays, and with none cached the lookup is a logged 500. RSA keys of 2048 bits or more and EC P-256 keys are read; a key whose `use` is not `sig`, whose `alg` does not fit, a symmetric key and any other type are skipped. The keys skipped of a set that has usable ones are logged at Warn, once for each set of skipped keys. It panics for a `url` that is not https (http is allowed for `localhost`, `127.0.0.1` and `::1`) and for a negative option.

### `jwt.JWKSOptions`

```go
type JWKSOptions struct {
	Client     httpclient.Doer
	MinRefresh time.Duration
	MaxAge     time.Duration
	MaxSize    int64
	Clock      bites.Clock
}
```

JWKSOptions configures `JWKS`. `Client` fetches the document: an [`httpclient.Doer`](./httpclient.md#httpclientdoer), which an `*http.Client` and an `httpclient` `*Client` both are; nil is an `*http.Client` with a 10 second timeout that follows at most 5 redirects, to https only (an `http` url may also be redirected to `http` on the loopback). A client given has the same responsibility: one that follows a redirect to http would fetch keys in the clear. `MinRefresh` is the shortest time between two fetches, 1 minute when zero. `MaxAge` is how long a set is used, 1 hour when zero. `MaxSize` is the largest document read, 1 MiB when zero. `Clock` is the real clock when nil.

### `jwt.ErrNoToken`

```go
var ErrNoToken error
```

An empty token given to `Verify`: a 401 that wraps `bites.ErrNoCredential`, so a Provider that reads its token from somewhere the framework does not parse and has none says "absent", `AnyOf` tries the next policy and an `Opt` is left absent. No other error of the module wraps it: a token that is there and not good is the answer at once.

### `jwt.ErrMalformed`

```go
var ErrMalformed error
```

A token that is not three base64url parts, has bad JSON or one name twice in an object, has two claims whose names differ only in case, has a registered claim of the wrong type, is over `MaxSize`, has a `crit` header, or has padding or bytes outside the base64url alphabet.

### `jwt.ErrAlgorithm`

```go
var ErrAlgorithm error
```

A header whose `alg` is not the algorithm of the key selected for the token, `"none"` and an RS256 and HS256 swap included.

### `jwt.ErrUnknownKey`

```go
var ErrUnknownKey error
```

A `kid` the key source does not have, or no `kid` where several keys exist.

### `jwt.ErrSignature`

```go
var ErrSignature error
```

A signature that does not verify, or an ES256 signature that is not 64 bytes. An ES256 signature with a high `s` verifies as its low `s` form does (RFC 7518 does not ask for low-S), so key a deny list on `jti`, never on the token's bytes.

### `jwt.ErrExpired`

```go
var ErrExpired error
```

A token whose `exp` has passed, beyond the leeway.

### `jwt.ErrNotYetValid`

```go
var ErrNotYetValid error
```

A token whose `nbf` is in the future, or whose `iat` is in the future beyond the leeway.

### `jwt.ErrIssuer`

```go
var ErrIssuer error
```

An `iss` that is none of `Config.Issuers`.

### `jwt.ErrAudience`

```go
var ErrAudience error
```

An `aud` that holds none of `Config.Audiences`.

### `jwt.ErrNoExpiry`

```go
var ErrNoExpiry error
```

A token without `exp`, which is refused.

## Tokens for tests

`github.com/nevindra/bites/jwt/jwttest` is a package beside it that makes tokens for tests. It signs HS256 only and fails the test rather than return an error; the package verifies tokens and does not issue them in production.

### `jwttest.Token`

```go
func Token(tb testing.TB, secret []byte, kid string, claims any) string
```

Token returns an HS256 token signed with `secret`, naming `kid` in its header when it is not empty, whose payload is `claims` encoded as JSON: the test's own struct or map, which must encode as a JSON object. The jwt module refuses a token without `exp`, so the claims usually carry one, as Unix seconds on the app's clock. The test fails when `secret` is shorter than the 32 bytes `jwt.HS256` requires, or when `claims` is not a JSON object. Give the app `jwt.Keys(jwt.HS256(kid, secret))` with the same secret and kid.
