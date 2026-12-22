# password

**The module that hashes passwords with argon2id into one PHC string and checks them in constant time, tells when a stored hash should be replaced, refuses a stored hash that asks for too much memory, and bounds how many hashes run at once.**

**Guide:** [security](../guide/security.md#storing-passwords) · **Design:** [security](../design/security.md)

`github.com/nevindra/bites/modules/auth/password` is a package of the `modules/auth` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `golang.org/x/crypto` v0.58.0 (its `argon2` package) and does not import the core. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/auth/password && go test ./...`. The decision is [ADR 0100](../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md).

There are no options and no package-level state ([ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md)): the functions are methods of a `Hasher`, whose zero value is ready to use. A hash is m=64 MiB, t=3, p=1, a 16 byte random salt and a 32 byte key, written `$argon2id$v=19$m=65536,t=3,p=1$salt$key`; it takes about 70 ms and 64 MiB on a Ryzen 7 9700X. A wrong password is never an error.

### `password.Hasher`

```go
type Hasher struct {
	Legacy func(hash string) (Verifier, bool)
	// unexported fields
}
```

Hasher hashes and checks passwords, and holds the bound on how many run at once. The zero value is ready to use and has one optional setting, `Legacy` (below): at most 4 hashes run at once, or `GOMAXPROCS` when that is lower, so the peak is 64 MiB for each, 256 MiB at most. Make one for the program at start (`var passwords password.Hasher`) and share it, since the bound is the `Hasher`'s: two of them each allow their own hashes. When 16 calls for each slot are already waiting, the next is [`ErrBusy`](#passworderrbusy) at once. It must not be copied after first use, and `go vet` reports a copy.

### `password.Hasher.Hash`

```go
func (h *Hasher) Hash(ctx context.Context, plain string) (string, error)
```

Hash returns the argon2id PHC string of plain with a new random salt, to be stored as it is in a text column. It waits for a hashing slot and gives up when ctx is done, with an error that wraps `ctx.Err()`. The password is used as the bytes it is: not trimmed, not Unicode-normalised, a NUL byte allowed. It returns `ErrEmpty` for an empty password and `ErrTooLong` over `MaxLen` bytes.

### `password.Hasher.Check`

```go
func (h *Hasher) Check(ctx context.Context, plain, encoded string) (Result, error)
```

Check reports whether plain matches encoded, a string `Hash` returned (or one `Legacy` reads), and hands the replacement in `Result.NewHash` when encoded should be replaced. A wrong password is `Result{}` with a nil error. The error is only for a stored hash that cannot be checked (`ErrMalformed`, `ErrUnsupported`), a password over `MaxLen` (`ErrTooLong`), or a context that ended while waiting for a hashing slot. The comparison takes constant time.

**An empty `encoded` is an account that does not exist.** The password is checked against a decoy hash with the current parameters and the comparison's answer is thrown away, so the call takes as long as for a real account and is never OK; the error is nil, so it is a wrong password. It takes a slot like any check, so it can be `ErrBusy` or end with its context, and nothing of one call is kept for the next. Pass `user.PasswordHash` whether or not the lookup found the user (the zero value is `""`) and answer the same 401.

```go
res, err := passwords.Check(ctx, in.Body.Password, user.PasswordHash) // "" when there is no such user
switch {
case err != nil: // a 500 for a bad stored hash, a 400 for ErrTooLong
case !res.OK: // 401, for a wrong password and for no such user
case res.NewHash != "": // sign in, then store res.NewHash where the old hash was
}
```

### `password.Result`

```go
type Result struct {
	OK      bool
	NewHash string
}
```

Result is what `Check` found out. The zero `Result` is a wrong password. `OK` is true when the password matches, and is never true for an empty hash. `NewHash` is not empty only when `OK` is true and the stored hash should be replaced: it is weaker than the current parameters (less memory, fewer passes, a shorter salt or a shorter key; more lanes or more of anything is not weaker) or it came from `Legacy`. It is the argon2id hash of the same password with the current parameters, to store where the old one was. It is empty when `OK` is false, and when the new hash got no slot (the context ended while it waited, or the queue was full): the sign-in succeeded, and the next one tries again.

### `password.Verifier`

```go
type Verifier func(ctx context.Context, plain, hash string) (bool, error)
```

Verifier checks a password against a stored hash of an algorithm this module does not hash with (bcrypt, scrypt, argon2i, a salted SHA), for `Hasher.Legacy`. It reports whether plain matches hash, and an error only for a hash it cannot read. It must compare in constant time and must not retain plain.

### `password.Hasher.Legacy`

```go
Legacy func(hash string) (Verifier, bool)
```

Legacy, when not nil, is asked about every stored hash that does not begin `$argon2id$`: it returns the `Verifier` for that hash and true, or false for a hash it does not know, which is then `ErrUnsupported` as without it. It is how users imported from another system sign in and are moved to argon2id: a matching legacy hash is `OK` with a `NewHash`, unless the new hash got no slot ([`Result`](#passwordresult)). The `Verifier` runs inside a hashing slot, so the bound on concurrent hashes holds for it; its error is returned wrapped, and a panic of it gives the slot back. The module ships no bcrypt `Verifier`: it is a few lines over `golang.org/x/crypto/bcrypt` in the application. Set `Legacy` before the first call.

```go
passwords := password.Hasher{Legacy: func(hash string) (password.Verifier, bool) {
	if strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$") {
		return bcryptVerify, true
	}
	return nil, false
}}
```

### `password.MaxLen`

```go
const MaxLen = 1024
```

MaxLen is the longest password in bytes that `Hash` and `Check` accept. Argon2 has no limit of its own, so a hostile megabyte would cost CPU on every request. Bound the Input's field to it, so the client gets a 400 naming the field.

### `password.ErrBusy`

```go
var ErrBusy error
```

ErrBusy is a `Hash` or `Check` refused because the `Hasher` already has 16 calls for each of its slots waiting (64 with the usual 4 slots), about a second of hashing. It is the `Hasher` telling the caller to shed load, not a problem with the password or the stored hash. Answer 503 with `Retry-After: 1`: `modules/auth` does. The bound is the `Hasher`'s, as the slots are, so two `Hasher`s each allow their own queue.

### `password.ErrEmpty`

```go
var ErrEmpty error
```

ErrEmpty is an empty password given to `Hash`. An empty password is a missing field: refuse it with a 400 that names the field.

### `password.ErrTooLong`

```go
var ErrTooLong error
```

ErrTooLong is a password over `MaxLen` bytes, given to `Hash` or `Check`. Bound the field in the Input so the client gets a 400 that names it.

### `password.ErrMalformed`

```go
var ErrMalformed error
```

ErrMalformed is a stored hash that is not an argon2id PHC string: over 512 bytes, not `$`-separated into six parts, a parameter missing, out of order or not a decimal number, a salt or key that is not unpadded base64. It is a problem with the stored value, never with the password: log it and answer 500.

### `password.ErrUnsupported`

```go
var ErrUnsupported error
```

ErrUnsupported is a stored hash that is well formed but not one this module checks: another algorithm (`bcrypt`, `argon2i`, `scrypt`), a version other than 19, a parameter outside m 8 to 131072 KiB, t 1 to 8, p 1 to 16 (and m at least 8*p), or a salt outside 8 to 64 bytes or a key outside 16 to 64 bytes. The limits stop a row an attacker wrote from choosing how much memory a sign-in takes. The error text names the value and the limit.

## What it costs

On a Ryzen 7 9700X pinned to two cores, Go 1.27.4: `Hash` 70.0 to 72.6 ms and `Check` 70.0 to 74.7 ms over five runs, each 67.1 MB and 36 or 37 allocations; eight hashes at once peak at 513 MiB of heap ([the measurements](../research/password/results.md)). None of the core's allocation or memory guards moves.
