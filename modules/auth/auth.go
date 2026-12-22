// Package auth is sign-in as one call: Accounts.Attempt checks an email and a password against the
// application's accounts and answers the account, or the one 401 for any failure, so the handler
// that signs a user in is the call and the session it opens.
//
//	accounts := auth.New(auth.Options[Account]{
//		Find:     func(ctx context.Context, email auth.Email) (Account, string, error) { ... }, // the account and its hash
//		SetHash:  func(ctx context.Context, a Account, oldHash, newHash string) error { ... }, // a stronger hash, after a sign-in
//		PerClient: limit.NewRate(limit.RateOptions{Name: "login-client", Limit: 5, Period: time.Minute}),
//		PerEmail:  limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 50, Period: time.Minute}),
//	})
//
//	// With Req bites.Request on the handler's Input struct:
//	acct, err := accounts.Attempt(ctx, in.Req.ClientAddr(), in.Body.Email, in.Body.Password) // a 401, a 429 or the account
//	in.Session.Set(Login{UserID: acct.ID})                                                   // the session stays in the handler
//
// The module owns the steps of a sign-in that an application gets wrong by leaving one out, and
// Attempt's doc comment lists each. It owns no table, no route and no session: the application
// finds its accounts, stores its hashes and opens its sessions, so the cookie is still the visible
// part of the answer and the accounts are the application's own rows. It uses the password module
// for the hash ([ADR 0100]) and a limit.Rate for the limit, and depends on both, which is why it
// is a module and not part of the core.
//
// [ADR 0100]: https://github.com/nevindra/bites/blob/master/docs/adr/0100-a-password-is-hashed-with-argon2id-by-a-module-whose-hash-carries-its-parameters-and-whose-memory-is-bounded.md
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"runtime"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/auth/password"
)

// invalidMessage is the detail of the 401 a failed attempt answers: the same words for a wrong
// password, an email with no account and an account with no password.
const invalidMessage = "the email or the password is wrong"

type invalidCredentials struct{}

func (invalidCredentials) Error() string { return "auth: " + invalidMessage }

// HTTPError is the answer: a 401 whose detail is the same for every failed attempt. It builds a
// new value each time, so no answer shares one that a later change could alter.
func (invalidCredentials) HTTPError() *bites.StatusError {
	return bites.Unauthorized(invalidMessage).WithCode("unauthorized")
}

// busy is password.ErrBusy as a handler returns it: the 503 with Retry-After: 1 that tells the
// client to try again, for Attempt and Hash alike. errors.Is(err, password.ErrBusy) finds it.
type busy struct{}

func (busy) Error() string { return "auth: " + password.ErrBusy.Error() }
func (busy) Unwrap() error { return password.ErrBusy }

func (busy) HTTPError() *bites.StatusError {
	return bites.ServiceUnavailable("too many passwords are being hashed; retry in a second").WithHeader("Retry-After", "1")
}

// mapBusy is err, with a busy Hasher stated as its answer.
func mapBusy(err error) error {
	if errors.Is(err, password.ErrBusy) {
		return busy{}
	}
	return err
}

// ErrInvalidCredentials is what Attempt answers when the email and the password do not sign
// anyone in: a 401 with the detail "the email or the password is wrong", whether the password
// is wrong, no account has the email, or the account has no password. Compare it with
// errors.Is; returned from a handler it is the 401, so a handler passes it through. The route
// lists the status with bites.ErrorStatuses(401) when the API document should show it.
var ErrInvalidCredentials error = invalidCredentials{}

// Options says where an application keeps its accounts. Find, SetHash, PerClient and PerEmail are
// required: New panics naming the line that called it for a nil one, since a sign-in without a limit or
// without a way to store a stronger hash is a hole, and there is no switch to turn the limit off.
type Options[A any] struct {
	// Find returns the account with the email and its stored hash, the whole PHC string of the
	// password module ($argon2id$...), as the account's column holds it. The email is the
	// canonical form of Email: trimmed and lower-case. An email with no account is an error that
	// is a 404 (pg.ErrNotFound, bites.NotFound(...), or any error whose chain has a
	// bites.HasStatus or *bites.StatusError of status 404), and Attempt then checks the password
	// against a decoy and answers ErrInvalidCredentials; the returned account and hash are not read.
	// Any other error is a failure of the store: Attempt returns it, and it is a 500. An account
	// that has no password (it signs in another way) returns its value and an empty hash, and is
	// answered ErrInvalidCredentials as an unknown email is. Required.
	Find func(ctx context.Context, email Email) (A, string, error)

	// SetHash replaces oldHash with newHash, both PHC strings, as the account's stored hash, only
	// where the account still holds oldHash: Attempt calls it after a sign-in whose stored hash
	// was weaker than the current parameters (or read through Hasher.Legacy), so each account
	// moves to the current parameters at its next sign-in. Its error does not fail the sign-in:
	// Attempt logs it as a warning and signs the user in with the old hash kept. Required.
	//
	// Compare oldHash in the write itself, such as UPDATE users SET password_hash = $3 WHERE
	// id = $1 AND password_hash = $2 with oldHash as $2 and newHash as $3. oldHash is the hash Find
	// returned for this sign-in, and Attempt spends the time of two hashes between Find and
	// SetHash, so a write by id alone puts the old password back over one that was changed or
	// reset meanwhile. A write that found the hash changed returns nil.
	SetHash func(ctx context.Context, a A, oldHash, newHash string) error

	// PerClient is the strict limit of tries: Attempt takes one try from it for every attempt,
	// keyed on the email and the client address together, before it looks the email up, so a
	// guesser is stopped at its own address and cannot lock the account's owner out from another,
	// and an email with no account spends tries as one with an account does, so the 429 does not
	// say which emails exist. An IPv4 address counts as itself and an IPv6 one as its /64. Make it
	// with limit.NewRate and a Name of its own, such as "login-client", 5 tries a Minute; give it a
	// Store (pg/ratelimit, redis/ratelimit) when the application runs more than one instance, so the
	// limit holds across them. Required.
	//
	// Neither limit stops one address trying a password on many accounts: put a limit.Rate keyed by
	// the client address on the route as well (Rate.Serve, or a Router's Use), as bites new -auth
	// does. The module has no third limiter for it.
	//
	// The key is <email>|<client>. Every request with no address (the zero netip.Addr, as over a
	// Unix socket) has the client "unknown", so its key is <email>|unknown: there the 5 tries of one
	// email are shared by everyone who tries it, and another email has its own 5.
	PerClient *limit.Rate

	// PerEmail is the looser limit behind PerClient: Attempt takes one try from it, keyed on the
	// email alone, for every attempt PerClient allowed, so guesses spread over many addresses are
	// still bounded for one account. Give it several times PerClient's rate, such as 50 tries a
	// Minute (10 times the 5 of PerClient): the closer it is to PerClient, the less it is worth to
	// an attacker who wants to lock the owner out, since every attempt counts against it, the
	// owner's included. Make it with limit.NewRate and a Name of its own, such as "login-email".
	// Required.
	PerEmail *limit.Rate

	// Hasher hashes and checks the passwords. Nil is a Hasher the module makes with the password
	// module's current parameters (argon2id, 64 MiB, 3 passes) and no Legacy reader; give your
	// own to read hashes of another algorithm through its Legacy field. The Hasher bounds how
	// many hashes run at once, 4 at most: share one between Accounts that sign in the same
	// users.
	Hasher *password.Hasher
}

// Accounts signs users in against the accounts of one Options. Make one with New when the program
// starts and share it: it is safe for concurrent use, and the zero value is not usable.
type Accounts[A any] struct {
	o      Options[A]
	hasher *password.Hasher
}

// New returns the Accounts of o. It connects to nothing and reads no account. It panics, with
// `auth.New: <reason>` and `registered at file.go:N` naming the line that called it, when Find,
// SetHash, PerClient or PerEmail is nil.
func New[A any](o Options[A]) *Accounts[A] {
	_, file, line, _ := runtime.Caller(1)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("auth.New: %s\n\tregistered at %s:%d", fmt.Sprintf(format, args...), filepath.Base(file), line))
	}
	switch {
	case o.Find == nil:
		fail("Find is nil: give the function that returns the account with the email and its stored hash (a 404 error when there is none), such as func(ctx context.Context, email auth.Email) (Account, string, error)")
	case o.SetHash == nil:
		fail("SetHash is nil: give the function that stores a stronger hash for an account after a sign-in, such as func(ctx context.Context, a Account, oldHash, newHash string) error that updates the password column only where it still holds oldHash")
	case o.PerClient == nil:
		fail("PerClient is nil: a sign-in without a limit of tries per email and client address can be guessed at without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: \"login-client\", Limit: 5, Period: time.Minute})")
	case o.PerEmail == nil:
		fail("PerEmail is nil: a sign-in without a limit of tries per email can be guessed at from many addresses without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: \"login-email\", Limit: 50, Period: time.Minute})")
	}
	h := o.Hasher
	if h == nil {
		h = new(password.Hasher)
	}
	return &Accounts[A]{o: o, hasher: h}
}

// Attempt signs an email and a password in against the accounts, and returns the account. It does
// these things, in this order, so that an application does not write them and cannot leave one out:
//
//  1. It takes one try from PerClient for the email and client address together, then one from
//     PerEmail for the email, before it looks anything up. The sixth try in a minute (a limit of 5)
//     from one address is a 429 with Retry-After, for an email that has an account and for one that
//     has none alike, and it spends nothing of PerEmail. A store that fails is an error and a 500:
//     the sign-in is refused, never let through unlimited.
//  2. It calls Find. An email with no account (an error that is a 404) is checked against a decoy
//     hash, so the call takes as long as for an account and the answer does not say which emails
//     are registered; any other error of Find is returned as a 500.
//  3. It checks the password against the stored hash, in constant time, through the Hasher. A
//     wrong password, an email with no account, an account with no password and a password
//     over password.MaxLen bytes are one answer: ErrInvalidCredentials, a 401 with one detail.
//     A Hasher with as many calls waiting as it allows is password.ErrBusy, a 503 with
//     Retry-After: 1.
//  4. After a right password it calls PerClient.Reset for the email and address, so the tries a user
//     spent mistyping it are forgiven; PerEmail is not reset. A Reset that fails is logged at Warn
//     and the sign-in goes on.
//  5. It hands the account to the caller, and if the stored hash was weaker than the Hasher's
//     parameters it calls SetHash with the stronger one first. A SetHash that fails is logged as a
//     warning (with the request's method and route and the error, and neither the password nor a hash) and the
//     sign-in succeeds, since the password was right and the hash is tried again at the next
//     sign-in. It is the one failure of Attempt that is not returned.
//
// A stored hash that cannot be read (password.ErrMalformed, password.ErrUnsupported) is not a wrong
// password but a damaged row: it is returned wrapped, a 500 that names the cause. The email is
// taken in its canonical form: an Email made by a conversion and not by decoding (auth.Email(" A@B.co "))
// is trimmed of ASCII white space and lower-cased (A to Z only) as the decoder does, so the limit and Find see one spelling of an address,
// and one over 254 bytes is no account's, so it is ErrInvalidCredentials at once. The session is not
// opened: the handler opens it, so the cookie is the visible part of the answer.
//
// Those two, the trimming and lower-casing and the 254 bytes, are all Attempt checks of the email.
// It does not check that an Email made by a conversion is an address: auth.Email("admin@localhost"),
// which decoding refuses, is looked up as it is, so an account that an older system or an operator
// made still signs in. The limits and the constant-time check of the password apply to it as to any
// other. Take a client's address as an auth.Email field of the Input, which refuses one that is
// not an address with a 400.
func (a *Accounts[A]) Attempt(ctx context.Context, client netip.Addr, email Email, plain string) (A, error) {
	var zero A
	email = canonical(email)
	if len(email) > maxEmail {
		return zero, ErrInvalidCredentials
	}
	strict := string(email) + "|" + clientKey(client)
	if err := a.o.PerClient.Allow(ctx, strict); err != nil {
		return zero, err
	}
	if err := a.o.PerEmail.Allow(ctx, string(email)); err != nil {
		return zero, err
	}
	acct, hash, err := a.o.Find(ctx, email)
	if err != nil {
		if !isNotFound(err) {
			return zero, fmt.Errorf("auth: Find failed for the account of an email: %w", err)
		}
		hash = ""
	}
	res, err := a.hasher.Check(ctx, plain, hash)
	switch {
	case errors.Is(err, password.ErrTooLong):
		return zero, ErrInvalidCredentials
	case errors.Is(err, password.ErrBusy):
		return zero, mapBusy(err)
	case err != nil:
		return zero, fmt.Errorf("auth: the password could not be checked: %w", err)
	case !res.OK || hash == "":
		return zero, ErrInvalidCredentials
	}
	// The password was right: the tries this email and address spent are forgiven, so a user who
	// mistyped four times is not locked out of the fifth sign-in. PerEmail keeps its count, since
	// it bounds guesses from many addresses. A store that fails to forget is logged, not an error.
	if err := a.o.PerClient.Reset(ctx, strict); err != nil {
		bites.Logger(ctx).Warn("auth: the tries of a successful sign-in were not forgiven, so they count against the next sign-in from this address",
			"error", err)
	}
	if res.NewHash != "" {
		if err := a.o.SetHash(ctx, acct, hash, res.NewHash); err != nil {
			bites.Logger(ctx).Warn("auth: a stronger password hash was not stored, so the sign-in goes on with the old one and it is tried again at the next sign-in",
				"error", err)
		}
	}
	return acct, nil
}

// clientKey is the part of the strict limit's key that names the client: an IPv4 address as it is,
// an IPv6 one as its /64 (one subscriber holds the whole of it), the zero Addr as "unknown", which
// every request with no address shares.
func clientKey(a netip.Addr) string {
	a = a.Unmap()
	switch {
	case !a.IsValid():
		return "unknown"
	case a.Is6():
		return netip.PrefixFrom(a, 64).Masked().String()
	}
	return a.String()
}

// Hash returns the hash to store for a new account's password, a PHC string of the Hasher's
// current parameters: sign-up's one call. The password is used as the bytes it is, not trimmed
// and not normalised, as Attempt checks it. An empty password is password.ErrEmpty and one over
// password.MaxLen bytes password.ErrTooLong: refuse both in the Input with validate:"min=..,max=.."
// so the client gets a 400 that names the field. It waits for one of the Hasher's slots and gives
// up when ctx is done. When the Hasher already has as many calls waiting as it allows, the error
// is password.ErrBusy to errors.Is and states a 503 with Retry-After: 1, so a handler returns it as
// it is.
func (a *Accounts[A]) Hash(ctx context.Context, plain string) (string, error) {
	hash, err := a.hasher.Hash(ctx, plain)
	return hash, mapBusy(err)
}

// isNotFound reports whether err is an answer of 404: a *bites.StatusError, or a bites.HasStatus
// such as pg.ErrNotFound, anywhere in its chain. It is the one test of "no such account" Find
// needs, so the module does not import the database module.
func isNotFound(err error) bool {
	var se *bites.StatusError
	if errors.As(err, &se) && se.Status == 404 {
		return true
	}
	var hs bites.HasStatus
	if errors.As(err, &hs) {
		if se := hs.HTTPError(); se != nil && se.Status == 404 {
			return true
		}
	}
	return false
}
