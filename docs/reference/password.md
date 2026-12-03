# password

**The module that hashes passwords with argon2id into one PHC string and checks them in constant time, tells when a stored hash should be replaced, refuses a stored hash that asks for too much memory, and bounds how many hashes run at once.**

**Guide:** [security](../guide/security.md#storing-passwords) · **Design:** [security](../design/security.md)

`github.com/nevindra/bites/modules/password` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `golang.org/x/crypto` v0.58.0 (its `argon2` package) and does not import the core. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/password && go test ./...`. The decision is [ADR 0100](../adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md).

There are no options and no package-level state ([ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md)): the functions are methods of a `Hasher`, whose zero value is ready to use. A hash is m=64 MiB, t=3, p=1, a 16 byte random salt and a 32 byte key, written `$argon2id$v=19$m=65536,t=3,p=1$salt$key`; it takes about 70 ms and 64 MiB on a Ryzen 7 9700X. A wrong password is never an error.

### `password.Hasher`

```go
type Hasher struct { /* unexported */ }
```

Hasher hashes and checks passwords, and holds the bound on how many run at once. The zero value is ready to use and has no settings: at most 4 hashes run at once, or `GOMAXPROCS` when that is lower, so the peak is 64 MiB for each, 256 MiB at most. Make one for the program at start (`var passwords password.Hasher`) and share it, since the bound is the `Hasher`'s: two of them each allow their own hashes. It must not be copied after first use, and `go vet` reports a copy.

### `password.Hasher.Hash`

```go
func (h *Hasher) Hash(ctx context.Context, plain string) (string, error)
```

Hash returns the argon2id PHC string of plain with a new random salt, to be stored as it is in a text column. It waits for a hashing slot and gives up when ctx is done, with an error that wraps `ctx.Err()`. The password is used as the bytes it is: not trimmed, not Unicode-normalised, a NUL byte allowed. It returns `ErrEmpty` for an empty password and `ErrTooLong` over `MaxLen` bytes.

### `password.Hasher.Check`

```go
func (h *Hasher) Check(ctx context.Context, plain, encoded string) (Result, error)
```

Check reports whether plain matches encoded, a string `Hash` returned, and whether encoded should be replaced. A wrong password is `Result{}` with a nil error. The error is only for a stored hash that cannot be checked (`ErrMalformed`, `ErrUnsupported`), a password over `MaxLen` (`ErrTooLong`, returned before the stored hash is read), or ctx done while waiting for a hashing slot. The comparison takes constant time. An account that does not exist has no stored hash: call `CheckNone` for it, never skip the check.

```go
res, err := passwords.Check(ctx, in.Body.Password, user.PasswordHash)
switch {
case err != nil: // a 500 for a bad stored hash, a 400 for ErrTooLong
case !res.OK: // 401
case res.Rehash: // sign in, then store a new Hash of the same password
}
```

### `password.Hasher.CheckNone`

```go
func (h *Hasher) CheckNone(ctx context.Context, plain string) (Result, error)
```

CheckNone is the check for a sign-in whose account does not exist: it takes as long as a `Check` against a hash with the current parameters and never reports OK, so the time of the answer does not tell an attacker which e-mails are registered. Call it with the password that was sent and answer 401 as for a wrong password. It returns `ErrTooLong` and the context's error like `Check` and `Result{}` otherwise. The first call also makes the fixed hash it checks against (a hash of 32 random bytes nobody holds), which costs one more hash.

```go
user, found := lookup(in.Body.Email)
if !found {
	_, err := passwords.CheckNone(ctx, in.Body.Password)
	// answer 401, as for a wrong password (or the error's status if err != nil)
}
```

### `password.Result`

```go
type Result struct {
	OK     bool
	Rehash bool
}
```

Result is what `Check` found out. The zero `Result` is a wrong password. `OK` is true when the password matches. `Rehash` is true only when `OK` is true and the stored hash is weaker than the current parameters: less memory, fewer passes, a shorter salt or a shorter key. Hash the password again and store the new hash. More lanes or more of any parameter is not weaker.

### `password.MaxLen`

```go
const MaxLen = 1024
```

MaxLen is the longest password in bytes that `Hash` and `Check` accept. Argon2 has no limit of its own, so a hostile megabyte would cost CPU on every request. Bound the Input's field to it, so the client gets a 400 naming the field.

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
