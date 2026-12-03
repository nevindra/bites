// Package password hashes and checks passwords with argon2id (RFC 9106), the one algorithm and the
// one encoding, so an application stores a password in one call and checks it in one call.
//
// It depends on golang.org/x/crypto/argon2, which is why it is a module and not part of the core.
// Its functions are methods of a Hasher, whose zero value is ready to use, because the bound on how
// many hashes run at once has to live somewhere and ADR 0026 allows no package-level state: make
// one Hasher at start and share it.
//
//	var passwords password.Hasher
//
//	hash, err := passwords.Hash(ctx, in.Body.Password) // store hash in the users table
//
//	res, err := passwords.Check(ctx, in.Body.Password, user.PasswordHash)
//	switch {
//	case err != nil: // the stored hash is malformed or unsupported, or the password is over MaxLen
//	case !res.OK: // a wrong password is not an error: answer 401
//	case res.Rehash: // right password, weaker stored parameters: Hash it again and store the new one
//	}
//
//	// no account for that e-mail: take as long as a Check, so the answer does not say so
//	_, err = passwords.CheckNone(ctx, in.Body.Password)
//
// The hash is a PHC string, $argon2id$v=19$m=65536,t=3,p=1$salt$key, so the parameters travel with
// it and a later release can raise them: Check says through Result.Rehash that a stored hash is
// weaker than the current parameters. The salt is 16 random bytes and the key 32 bytes.
//
// Safety is on by default and has no switch. A password is at most MaxLen bytes. A stored hash that
// asks for more than 128 MiB, 8 passes or 16 lanes is refused, since the hash may come from a table
// an attacker wrote to. A Hasher runs at most 4 hashes at once (GOMAXPROCS when lower), because
// each holds 64 MiB while it runs: at most 256 MiB however many sign-ins arrive. The others wait for
// a slot or for their context.
package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// The parameters Hash uses: 64 MiB, 3 passes, 1 lane, above OWASP's minimum (19 MiB, 2 passes, 1
// lane), on one lane so a hash is one core and its memory is the cost to bound. A stored hash is
// refused beyond maxMemory, maxPasses and maxLanes.
const (
	memory  = 64 * 1024 // KiB
	passes  = 3
	lanes   = 1
	saltLen = 16 // bytes
	keyLen  = 32 // bytes

	maxMemory  = 128 * 1024 // KiB
	maxPasses  = 8
	maxLanes   = 16
	maxEncoded = 512
)

// MaxLen is the longest password in bytes that Hash and Check accept: 1024. Argon2 has no limit of
// its own, so a hostile megabyte would cost CPU on every request. Bound the Input's field to it.
const MaxLen = 1024

// The errors Hash and Check return. A wrong password is never one of them.
var (
	// ErrEmpty is an empty password given to Hash. An empty password is a missing field, so check it
	// as the Input's constraint does, with a 400 that names the field.
	ErrEmpty = errors.New("password: the password is empty; refuse it before hashing, with a 400 that names the field")
	// ErrTooLong is a password over MaxLen bytes, given to Hash or Check. Bound the field in the Input
	// so the client gets a 400 naming it.
	ErrTooLong = errors.New("password: the password is over " + strconv.Itoa(MaxLen) + " bytes; bound the field in the Input so the client gets a 400 that names it")
	// ErrMalformed is a stored hash that is not an argon2id PHC string, with a salt and a key of
	// valid base64. It is a problem with the stored value, never with the password.
	ErrMalformed = errors.New("password: the stored hash is not a PHC string $argon2id$v=19$m=..,t=..,p=..$salt$key")
	// ErrUnsupported is a stored hash that is well formed but not one this module checks: another
	// algorithm (bcrypt, argon2i, scrypt), another version, parameters over 128 MiB, 8 passes or 16
	// lanes, or a salt outside 8 to 64 bytes or a key outside 16 to 64 bytes.
	ErrUnsupported = errors.New("password: the stored hash is not one this module checks")
)

// Result is what Check found out. The zero Result is a wrong password.
type Result struct {
	// OK is true when the password matches the stored hash.
	OK bool
	// Rehash is true when OK is true and the stored hash is weaker than the current parameters (less
	// memory, fewer passes, a shorter salt or key). Hash the password again and store the new hash.
	// It is false when OK is false: a wrong password says nothing about the hash.
	Rehash bool
}

// Hasher hashes and checks passwords, and holds the bound on how many run at once. The zero value
// is ready to use and has no settings: at most min(4, GOMAXPROCS) hashes run at once, so the peak is
// 64 MiB for each, 256 MiB at most. Make one Hasher when the program starts and share it, since
// the bound is the Hasher's: two Hashers each allow their own hashes. A Hasher must not be copied
// after first use; go vet reports a copy.
type Hasher struct {
	slotsOnce sync.Once
	slots     chan struct{}

	decoyOnce sync.Once
	decoy     string
	decoyErr  error
}

// acquire waits for a slot or for ctx, and returns the function that gives the slot back.
func (h *Hasher) acquire(ctx context.Context) (func(), error) {
	h.slotsOnce.Do(func() { h.slots = make(chan struct{}, min(4, runtime.GOMAXPROCS(0))) })
	s := h.slots
	select {
	case s <- struct{}{}:
		return func() { <-s }, nil
	default:
	}
	select {
	case s <- struct{}{}:
		return func() { <-s }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("password: gave up waiting for one of the %d hashing slots: %w", cap(s), ctx.Err())
	}
}

// Hash returns the argon2id PHC string of plain, with a new random salt, to be stored as it is. It
// waits for a hashing slot (see Hasher) and gives up when ctx is done, wrapping ctx.Err(). It
// returns ErrEmpty for an empty password and ErrTooLong over MaxLen bytes. The password is used as
// the bytes it is: it is not trimmed and not Unicode-normalised.
func (h *Hasher) Hash(ctx context.Context, plain string) (string, error) {
	if plain == "" {
		return "", ErrEmpty
	}
	if len(plain) > MaxLen {
		return "", ErrTooLong
	}
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt) // never fails since Go 1.24: it crashes the program instead
	release, err := h.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	key := argon2.IDKey([]byte(plain), salt, passes, memory, lanes, keyLen)
	return encode(memory, passes, lanes, salt, key), nil
}

// Check reports whether plain matches encoded, a string Hash returned, and whether encoded should
// be replaced. A wrong password is Result{} with a nil error; the error is only for a stored hash
// that cannot be checked (ErrMalformed, ErrUnsupported), a password over MaxLen (ErrTooLong), or
// ctx done while waiting for a hashing slot (wrapping ctx.Err()). The comparison takes constant
// time. An account that does not exist has no stored hash: do not skip Check for it, call
// CheckNone, or the answer is faster for an account that does not exist.
func (h *Hasher) Check(ctx context.Context, plain, encoded string) (Result, error) {
	if len(plain) > MaxLen {
		return Result{}, ErrTooLong
	}
	p, err := decode(encoded)
	if err != nil {
		return Result{}, err
	}
	release, err := h.acquire(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	key := argon2.IDKey([]byte(plain), p.salt, p.t, p.m, p.p, uint32(len(p.key)))
	if subtle.ConstantTimeCompare(key, p.key) != 1 {
		return Result{}, nil
	}
	weaker := p.m < memory || p.t < passes || len(p.salt) < saltLen || len(p.key) < keyLen
	return Result{OK: true, Rehash: weaker}, nil
}

// CheckNone is the Check for a sign-in whose account does not exist: it takes as long as a Check
// against a hash with the current parameters and never reports OK, so the time of the answer does
// not tell an attacker which e-mails are registered. Call it with the password that was sent, and
// answer 401 as for a wrong password. It returns the errors of Check that do not concern a stored
// hash (ErrTooLong, a done context) and Result{} otherwise. The first call also makes the fixed
// hash it checks against, which costs one more hash; it is a hash of a random value that nobody
// knows.
func (h *Hasher) CheckNone(ctx context.Context, plain string) (Result, error) {
	h.decoyOnce.Do(func() {
		var secret [32]byte
		_, _ = rand.Read(secret[:])
		h.decoy, h.decoyErr = h.Hash(context.Background(), base64.RawStdEncoding.EncodeToString(secret[:]))
	})
	if h.decoyErr != nil {
		return Result{}, h.decoyErr
	}
	if _, err := h.Check(ctx, plain, h.decoy); err != nil {
		return Result{}, err
	}
	return Result{}, nil
}

type params struct {
	m, t      uint32
	p         uint8
	salt, key []byte
}

func encode(m, t uint32, p uint8, salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return "$argon2id$v=" + strconv.Itoa(argon2.Version) + "$m=" + strconv.FormatUint(uint64(m), 10) +
		",t=" + strconv.FormatUint(uint64(t), 10) + ",p=" + strconv.FormatUint(uint64(p), 10) +
		"$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(key)
}

func decode(s string) (params, error) {
	var zero params
	if len(s) > maxEncoded {
		return zero, fmt.Errorf("%w: it is %d bytes and a hash of this module is under %d", ErrMalformed, len(s), maxEncoded)
	}
	parts := strings.Split(s, "$")
	if len(parts) < 2 || parts[0] != "" {
		return zero, ErrMalformed
	}
	if parts[1] != "argon2id" {
		return zero, fmt.Errorf("%w: its algorithm is %q and only argon2id is checked", ErrUnsupported, trunc(parts[1]))
	}
	if len(parts) != 6 {
		return zero, ErrMalformed
	}
	v, ok := strings.CutPrefix(parts[2], "v=")
	if !ok || v == "" {
		return zero, fmt.Errorf("%w: the version field is %q", ErrMalformed, trunc(parts[2]))
	}
	if v != strconv.Itoa(argon2.Version) {
		return zero, fmt.Errorf("%w: its version is %s and only %d is checked", ErrUnsupported, trunc(v), argon2.Version)
	}
	fields := strings.Split(parts[3], ",")
	if len(fields) != 3 {
		return zero, fmt.Errorf("%w: the parameters %q are not m=..,t=..,p=..", ErrMalformed, trunc(parts[3]))
	}
	var n [3]uint64
	for i, name := range [3]string{"m", "t", "p"} {
		val, ok := strings.CutPrefix(fields[i], name+"=")
		if !ok {
			return zero, fmt.Errorf("%w: the parameters %q are not m=..,t=..,p=..", ErrMalformed, trunc(parts[3]))
		}
		x, err := strconv.ParseUint(val, 10, 32)
		if err != nil || val == "" || val[0] == '+' {
			return zero, fmt.Errorf("%w: %s is not a number", ErrMalformed, name)
		}
		n[i] = x
	}
	m, t, th := n[0], n[1], n[2]
	switch {
	case m < 8 || m > maxMemory:
		return zero, fmt.Errorf("%w: m=%d KiB is outside 8 to %d, the most a stored hash may ask for", ErrUnsupported, m, maxMemory)
	case t < 1 || t > maxPasses:
		return zero, fmt.Errorf("%w: t=%d is outside 1 to %d passes", ErrUnsupported, t, maxPasses)
	case th < 1 || th > maxLanes:
		return zero, fmt.Errorf("%w: p=%d is outside 1 to %d lanes", ErrUnsupported, th, maxLanes)
	case m < 8*th:
		return zero, fmt.Errorf("%w: m=%d is under 8*p", ErrUnsupported, m)
	}
	b64 := base64.RawStdEncoding.Strict()
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return zero, fmt.Errorf("%w: the salt is not base64 without padding", ErrMalformed)
	}
	key, err := b64.DecodeString(parts[5])
	if err != nil {
		return zero, fmt.Errorf("%w: the key is not base64 without padding", ErrMalformed)
	}
	if len(salt) < 8 || len(salt) > 64 {
		return zero, fmt.Errorf("%w: the salt is %d bytes, outside 8 to 64", ErrUnsupported, len(salt))
	}
	if len(key) < 16 || len(key) > 64 {
		return zero, fmt.Errorf("%w: the key is %d bytes, outside 16 to 64", ErrUnsupported, len(key))
	}
	return params{m: uint32(m), t: uint32(t), p: uint8(th), salt: salt, key: key}, nil
}

// trunc keeps an error text short whatever a hostile stored value held.
func trunc(s string) string {
	if len(s) > 24 {
		return s[:24] + "..."
	}
	return s
}
