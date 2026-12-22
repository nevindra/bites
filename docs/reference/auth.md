# auth

**The module that signs a user in with one call: `Attempt` limits the tries per email and client address, checks the password against a decoy when there is no such account, answers the same 401 for every failure, and stores a stronger hash when the stored one is weak.**

**Guide:** [security](../guide/security.md#signing-in-with-the-auth-module) · **Design:** [security](../design/security.md)

`github.com/nevindra/bites/modules/auth` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)): it imports the core, `limit` and [`password`](./password.md), and no database. Its names are not checked by the documentation tests; its own tests are run with `cd modules/auth && go test ./...` and need no server. The decision is [ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md).

The module owns the steps of a sign-in that an application gets wrong by leaving one out, and nothing else: no table, no route and no session. The application finds its accounts, stores its hashes and opens the session in its handler, so the cookie is still the visible part of the answer.

```go
accounts := auth.New(auth.Options[Account]{
	Find: func(ctx context.Context, email auth.Email) (Account, string, error) {
		a, err := accountByEmail.One(ctx, db, string(email)) // pg.ErrNotFound is a 404: no such account
		return a, a.PasswordHash, err
	},
	SetHash: func(ctx context.Context, a Account, oldHash, newHash string) error {
		// UPDATE users SET password_hash = $3 WHERE id = $1 AND password_hash = $2
		_, err := upgradeHash.Exec(ctx, db, a.ID, oldHash, newHash) // no row: the password changed
		return err
	},
	PerClient: limit.NewRate(limit.RateOptions{Name: "login-client", Limit: 5, Period: time.Minute, Store: limits, OnStoreError: limit.FailClosed}),
	PerEmail:  limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 50, Period: time.Minute, Store: limits, OnStoreError: limit.FailClosed}),
})

// Client is the Provider of the address the request came from, which only the request has.
type Client struct{ Addr netip.Addr }

func clientOf(ctx context.Context, req bites.Request) (Client, error) {
	return Client{Addr: req.ClientAddr()}, nil
}

type Credentials struct {
	Email    auth.Email
	Password string `validate:"min=12,max=128"`
}

func (a *Auth) LogIn(ctx context.Context, in struct {
	Client  Client
	Session session.Session[Login]
	Body    Credentials
}) (User, error) {
	acct, err := a.accounts.Attempt(ctx, in.Client.Addr, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err // a 401, or a 429 with Retry-After
	}
	in.Session.Set(Login{UserID: acct.ID})
	return acct.User(), nil
}
```

The route lists the answers the API document cannot see inside the handler: `bites.ErrorStatuses(401, 429)`.

### `auth.Email`

```go
type Email string
```

Email is an email address that trims and lower-cases itself as it is decoded (the ASCII white space around it, and the letters A to Z) and refuses what is not an address, so sign-up and sign-in store and look up the same form: a field of this type is the address as the accounts table holds it, and a request with `" Ada@Example.COM "` reads `"ada@example.com"`. An address that is not valid, or is over 254 bytes, is a 400 naming the field (`expected a valid value of type auth.Email`, which never quotes the client's value).

The check is the core's `validate:"email"` ([Input](./input.md)), and a test holds the two together: one `@`, a local part of 1 to 64 characters of letters, digits, dots (none leading, trailing or doubled) and ``!#$%&'*+-/=?^_`{|}~``, and a domain of host name labels with at least one dot. A `string` field with that tag takes the same addresses and keeps the case and the spaces the client wrote, which is what this type is for. The API document describes it as a string of format `email`, in a JSON body and in a query parameter. A character that lower-cases to ASCII in Unicode but is not ASCII (the Kelvin sign U+212A, a dotted capital I U+0130) is not folded: the address check refuses it, as `validate:"email"` does.

```go
func (e *Email) UnmarshalText(text []byte) error
func (e Email) MarshalText() ([]byte, error)
func (e *Email) UnmarshalJSON(b []byte) error
func (e Email) MarshalJSON() ([]byte, error)
func (Email) JSONSchema() bites.JSONSchema
```

`UnmarshalText` and `UnmarshalJSON` trim, lower-case and check, and leave the value as it was when the text is not an address. The two writers give the address as it is held. `JSONSchema` is what states the format to the document; the JSON methods are there because the core accepts a `JSONSchema` method only on a type that reads and writes its own JSON.

### `auth.Options`

```go
type Options[A any] struct {
	Find      func(ctx context.Context, email Email) (A, string, error)
	SetHash   func(ctx context.Context, a A, oldHash, newHash string) error
	PerClient *limit.Rate
	PerEmail  *limit.Rate
	Hasher    *password.Hasher
}
```

`A` is the application's own account type: the module never reads its fields. `Find`, `SetHash`, `PerClient` and `PerEmail` are required, and `New` refuses a nil one.

- **`Find`** returns the account with the email and its stored hash, the whole PHC string of the `password` module (`$argon2id$...`), as the account's column holds it. The email is in the canonical form of `Email`. An email with no account is an error that is a 404: `pg.ErrNotFound`, `bites.NotFound(...)`, or any error whose chain holds a `bites.HasStatus` or a `*bites.StatusError` of status 404. `Attempt` then checks the password against a decoy and answers `ErrInvalidCredentials`, and the account and the hash a 404 returned are not read. Any other error is a failure of the store: `Attempt` returns it wrapped, and it is a 500. An account that has no password (it signs in another way) returns its value and an empty hash, and is answered `ErrInvalidCredentials` as an unknown email is.
- **`SetHash`** replaces `oldHash` with `newHash` as the account's stored hash, only where the account still holds `oldHash`. `Attempt` calls it after a sign-in whose stored hash was weaker than the `Hasher`'s parameters or was read through `Hasher.Legacy`, so each account moves to the current parameters at its next sign-in. Its error does not fail the sign-in. **Compare `oldHash` in the write itself** (`UPDATE users SET password_hash = $3 WHERE id = $1 AND password_hash = $2`): it is the hash `Find` returned for this sign-in, two hashes pass before `SetHash` runs, and a write by id alone puts the old password back over one reset meanwhile. A write that found the hash changed returns nil.
- **`PerClient`** is the strict limit of tries, keyed on the email and the client address together. Make it with `limit.NewRate` and a `Name` of its own, such as `login-client`, **5 tries a minute**. A guesser is stopped at its own address and cannot lock the owner out from another. An IPv4 address counts as itself and an IPv6 one as its `/64`; the key is `<email>|<client>`. The zero `netip.Addr` (a Unix socket) is the client `unknown`, so `<email>|unknown`: every such caller shares the tries of one email, and another email has its own.
- **`PerEmail`** is the looser cap behind it, keyed on the email alone, **50 tries a minute** in the example, so guesses spread over many addresses are still bounded for one account. Every attempt counts against it, the owner's too: an attacker who spends it from many addresses still locks the owner out until the minute ends, which is why it is ten times `PerClient`. Make it with `limit.NewRate` and a `Name` of its own, such as `login-email`.
- **Both** take a `Store` ([`pg/ratelimit`](./pgratelimit.md), [`redis/ratelimit`](./redisratelimit.md)) when the application runs more than one instance, so the limits hold across them. There is no way to turn either off. Neither stops one address trying a password on many accounts: a limit by client address across all accounts is a middleware of the route (`Rate.Serve`, or a Router's `Use`), as `bites new -auth` writes it. The module has no third limiter for it.
- **`Hasher`** hashes and checks. Nil is a `Hasher` the module makes: the `password` module's current parameters (argon2id, 64 MiB, 3 passes) and no `Legacy` reader. Give your own to read hashes of another algorithm through its `Legacy` field. A `Hasher` bounds how many hashes run at once, 4 at most, so share one between the `Accounts` that sign in the same users.

### `auth.New`

```go
func New[A any](o Options[A]) *Accounts[A]
```

New returns the `Accounts` of `o`. It connects to nothing and reads no account. It panics, `auth.New: <reason>` and `registered at file.go:N` on the next line, naming the line that called it, for each row of this table:

| Mistake | Message begins |
|---|---|
| `Find` is nil | `Find is nil: give the function that returns the account with the email and its stored hash (a 404 error when there is none), such as func(ctx context.Context, email auth.Email) (Account, string, error)` |
| `SetHash` is nil | `SetHash is nil: give the function that stores a stronger hash for an account after a sign-in, such as func(ctx context.Context, a Account, oldHash, newHash string) error that updates the password column only where it still holds oldHash` |
| `PerClient` is nil | `PerClient is nil: a sign-in without a limit of tries per email and client address can be guessed at without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: "login-client", Limit: 5, Period: time.Minute})` |
| `PerEmail` is nil | `PerEmail is nil: a sign-in without a limit of tries per email can be guessed at from many addresses without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 50, Period: time.Minute})` |

Not refused, because nothing can see it before a call: a `PerClient` or `PerEmail` with a `Limit` so large that it limits nothing, and a `Name` another limiter of the app also uses (a `Rate` made with `limit.NewRate` is checked against the others that the app's routes name, and one used only through `Allow` is not).

### `auth.Accounts`

```go
type Accounts[A any] struct { /* unexported fields */ }
```

Accounts signs users in against the accounts of one `Options`. Make one with `New` when the program starts and share it: it is safe for concurrent use, and the zero value is not usable.

### `auth.Accounts.Attempt`

```go
func (a *Accounts[A]) Attempt(ctx context.Context, client netip.Addr, email Email, plain string) (A, error)
```

Attempt signs an email and a password in against the accounts and returns the account. It does these things, in this order, and each is a choice an application does not write and cannot leave out:

1. **It takes one try from `PerClient` for the email and `client`, then one from `PerEmail` for the email, before it looks anything up.** The sixth try in a minute from one address is a 429 with `Retry-After`, for an email that has an account and for one that has none alike, a limited try costs no query, and a try `PerClient` refuses spends nothing of `PerEmail`. `client` is `Request.ClientAddr` from a Provider. A store that fails is an error and a 500: the sign-in is refused, never let through unlimited.
2. **It calls `Find`.** An email with no account is checked against a decoy hash, so the call takes as long as for an account and the answer does not say which emails are registered ([the measurement](../research/auth/results.md)). Any other error of `Find` is returned as a 500.
3. **It checks the password** against the stored hash, in constant time, through the `Hasher`. A wrong password, an email with no account, an account with no password and a password over `password.MaxLen` bytes are one answer: `ErrInvalidCredentials`, a 401 with one detail.
4. **It forgives the tries of a right password.** After step 3 it calls [`PerClient.Reset`](./limit.md#limitratereset) for the email and `client`, so the tries a user spent mistyping the password do not lock them out of the next sign-in. `PerEmail` is not reset, because it bounds guesses from many addresses. A `Reset` that fails is logged at Warn (`auth: the tries of a successful sign-in were not forgiven, so they count against the next sign-in from this address`) and the sign-in goes on.
5. **It hands over the account**, and if the stored hash was weaker than the `Hasher`'s parameters it calls `SetHash` with the stronger one first. A `SetHash` that fails is logged as a warning, `auth: a stronger password hash was not stored, so the sign-in goes on with the old one and it is tried again at the next sign-in`, with the request's method and route and the error, and neither the password nor a hash. The sign-in succeeds, since the password was right. It is the one failure of `Attempt` that is not returned.

A stored hash that cannot be read (`password.ErrMalformed`, `password.ErrUnsupported`) is not a wrong password but a damaged row: it is returned wrapped, a 500 that names the cause. A busy `Hasher` is a 503 with `Retry-After: 1` and `errors.Is(err, password.ErrBusy)`.

The email is taken in its canonical form. An `Email` made by a conversion and not by decoding (`auth.Email(" A@B.co ")`) is trimmed and lower-cased as the decoder does, so the limit and `Find` see one spelling of an address and the limit cannot be got round by case. One over 254 bytes is no account's: it is `ErrInvalidCredentials` at once, with no limit taken and no lookup.

Those two, the canonical form and the 254 bytes, are all `Attempt` checks of the email. It does not check that a converted value is an address: `auth.Email("admin@localhost")`, which decoding refuses, is looked up as it is, so an account an older system or an operator made still signs in. The limits and the constant-time password check apply to it as to any other. Take a client's address as an `auth.Email` field of the Input, which refuses one that is not an address with a 400.

The session is not opened: the handler opens it with `in.Session.Set`, so the cookie is the visible part of the answer.

### `auth.Accounts.Hash`

```go
func (a *Accounts[A]) Hash(ctx context.Context, plain string) (string, error)
```

Hash returns the hash to store for a new account's password: a PHC string of the `Hasher`'s current parameters, the same `Hasher` `Attempt` checks with. It is sign-up's one call. The password is used as the bytes it is, not trimmed and not normalised. An empty password is `password.ErrEmpty` and one over `password.MaxLen` bytes `password.ErrTooLong`: refuse both in the Input with `validate:"min=..,max=.."` so the client gets a 400 that names the field. It waits for one of the `Hasher`'s slots and gives up when `ctx` is done. A `Hasher` with as many calls waiting as it allows is a 503 with `Retry-After: 1` and `errors.Is(err, password.ErrBusy)`, as from `Attempt`, so return the error as it is.

### `auth.ErrInvalidCredentials`

```go
var ErrInvalidCredentials error
```

ErrInvalidCredentials is what `Attempt` answers when the email and the password do not sign anyone in: a 401 whose detail is `the email or the password is wrong`, whether the password is wrong, no account has the email, or the account has no password. Compare it with `errors.Is`. Returned from a handler it is the 401, so a handler passes it through; it is a `bites.HasStatus` that builds a new answer each time. List the status with `bites.ErrorStatuses(401)` when the API document should show it. It is the sign-in's own error: the core has no `ErrInvalidCredentials` any more, and a Provider that finds a credential not good returns `bites.Unauthorized(...)` ([`ErrNoCredential`](./security.md#errnocredential) is the absent one).

## What it costs

None of the core's four axes ([ADR 0003](../adr/0003-the-trade-budget.md)) moves: the module is not imported by the core. A call to `Attempt` costs the two limits' one `Take` each (a map lookup in memory, one statement in a store), one `Find`, and one argon2id hash of about 70 ms and 64 MiB on an idle Ryzen 7 9700X for an account or for the decoy alike, so a failed sign-in costs what a successful one does and a flood of them is bounded by the `Hasher` to four at once ([ADR 0100](../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md)). A sign-in whose stored hash is weaker costs one more hash and one `SetHash`, once per account.

### `auth.Email.MarshalJSON`, `auth.Email.UnmarshalJSON`, `auth.Email.MarshalText`, `auth.Email.UnmarshalText`, `auth.Email.JSONSchema`

```go
func (e Email) MarshalJSON() ([]byte, error)
func (e *Email) UnmarshalJSON(b []byte) error
func (e Email) MarshalText() ([]byte, error)
func (e *Email) UnmarshalText(text []byte) error
func (Email) JSONSchema() bites.JSONSchema
```

An [`Email`](#authemail) encodes as a string, in JSON and as text, as it is held. Decoding trims and lower-cases the text and checks it: a value that is not an address is an error and leaves the `Email` unchanged, which the core reports as a 400 naming the field. `JSONSchema` states the API document's description of an `Email`: a string of format `email`.
